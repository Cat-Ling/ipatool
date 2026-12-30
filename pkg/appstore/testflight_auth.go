package appstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	gohttp "net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"github.com/byteness/keyring"
	"github.com/majd/ipatool/v2/internal/storeauth"
	"howett.net/plist"
)

// TestFlightStoreUserAgent selects Apple's native Mac Store authentication
// protocol. A generic agent is rejected by both the Store and session API.
const (
	TestFlightStoreUserAgent      = "MacAppStore/3.0 TestFlight/4.4.0 (Macintosh; OS X 13.1; 22C65) AppleWebKit/8614.3.7.1.5 AMS/1 (dt:1)"
	defaultTestFlightBagURL       = "https://bag.itunes.apple.com/bag.xml?os=OS%20X&osVersion=13.1&deviceClass=Macintosh&product=TestFlight&productVersion=4.4.0&profile=Accounts&profileVersion=1&format=json"
	maxTestFlightAuthCodeAttempts = 3
)

type TestFlightLoginInput struct {
	Context         context.Context
	Account         Account
	AuthCode        string
	DeviceID        string
	TriggerAuthCode bool
	Verify          func(prompt string) (string, error)
}

type TestFlightLoginOutput struct {
	Session TestFlightSession
}

type TestFlightSessionInfoInput struct {
	Account Account
}

type TestFlightSessionInfoOutput struct {
	Session TestFlightSession
}

type testFlightStoreSession struct {
	DSID       string
	Storefront string
	Cookies    map[string]string
}

func (t *appstore) TestFlightSessionInfo(input TestFlightSessionInfoInput) (TestFlightSessionInfoOutput, error) {
	unlock, err := t.lockAuthState(context.Background())
	if err != nil {
		return TestFlightSessionInfoOutput{}, err
	}
	defer unlock()

	session, err := t.loadTestFlightSession(input.Account.DirectoryServicesID)
	if err != nil {
		return TestFlightSessionInfoOutput{}, err
	}

	return TestFlightSessionInfoOutput{Session: session}, nil
}

func (t *appstore) TestFlightRevoke() error {
	unlock, err := t.lockAuthState(context.Background())
	if err != nil {
		return err
	}
	defer unlock()

	sessionErr := t.removeOptionalKeychainKey(testFlightSessionKeychainKey, "TestFlight session")
	accountErr := t.removeOptionalKeychainKey(accountAnisetteKeychainKey, "account authentication state")
	legacyAccountErr := t.removeOptionalKeychainKey("anisette-account-v1", "legacy account authentication state")

	return errors.Join(sessionErr, accountErr, legacyAccountErr)
}

func (t *appstore) TestFlightLogin(input TestFlightLoginInput) (TestFlightLoginOutput, error) {
	ctx := input.Context
	if ctx == nil {
		ctx = context.Background()
	}

	if err := validateTestFlightAccount(input.Account); err != nil {
		return TestFlightLoginOutput{}, err
	}

	if input.Account.Email == "" || input.Account.Password == "" {
		return TestFlightLoginOutput{}, errors.New("TestFlight login requires an Apple ID and password; run 'ipatool auth login'")
	}

	authCode, err := normalizeAuthCode(input.AuthCode)
	if err != nil {
		return TestFlightLoginOutput{}, err
	}

	var savedDeviceID string
	if existing, loadErr := t.loadTestFlightSession(input.Account.DirectoryServicesID); loadErr == nil {
		savedDeviceID = existing.DeviceID
	}

	deviceID, err := resolveTestFlightDeviceID(input.DeviceID, savedDeviceID)
	if err != nil {
		return TestFlightLoginOutput{}, err
	}

	headers, gsAccount, err := t.signInTestFlightGrandSlam(ctx, input.Account.Email, input.Account.Password, authCode, input.TriggerAuthCode, input.Verify)
	if err != nil {
		return TestFlightLoginOutput{}, err
	}

	if gsAccount.PasswordToken == "" || gsAccount.DSID != input.Account.DirectoryServicesID {
		return TestFlightLoginOutput{}, errors.New("TestFlight authentication does not match the App Store account")
	}

	storeSession, err := t.exchangeTestFlightStore(ctx, input.Account.Email, gsAccount, headers)
	if err != nil {
		return TestFlightLoginOutput{}, err
	}

	session, err := t.authenticateTestFlightSession(ctx, storeSession, deviceID)
	if err != nil {
		return TestFlightLoginOutput{}, err
	}

	if _, err := t.testFlightListAppsWithSession(ctx, input.Account, session); err != nil {
		return TestFlightLoginOutput{}, err
	}

	if err := t.saveTestFlightSession(session); err != nil {
		return TestFlightLoginOutput{}, err
	}

	return TestFlightLoginOutput{Session: session}, nil
}

func (t *appstore) signInTestFlightGrandSlam(
	ctx context.Context,
	email string,
	password string,
	authCode string,
	triggerAuthCode bool,
	verify func(prompt string) (string, error),
) (gohttp.Header, storeauth.GrandSlamAccount, error) {
	headers, err := t.accountHeaders(ctx)
	if err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	account, err := storeauth.SignInGrandSlam(ctx, t.authHTTP, headers, email, password)
	if err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	if account.VerificationToken == "" {
		return headers, account, nil
	}

	if authCode != "" {
		headers, account, err = t.verifyTestFlightGrandSlamCode(ctx, headers, account, email, password, authCode)
		if err != nil {
			return nil, storeauth.GrandSlamAccount{}, err
		}

		if account.VerificationToken != "" {
			return nil, storeauth.GrandSlamAccount{}, sentinelError{
				target:  ErrInvalidAuthCode,
				message: "apple did not complete TestFlight verification; try a fresh 2FA code",
			}
		}

		return headers, account, nil
	}

	if verify == nil {
		if triggerAuthCode {
			if err := storeauth.VerifyGrandSlam(ctx, t.authHTTP, headers, account, ""); err != nil {
				return nil, storeauth.GrandSlamAccount{}, err
			}
		}

		return nil, storeauth.GrandSlamAccount{}, ErrAuthCodeRequired
	}

	if err := storeauth.VerifyGrandSlam(ctx, t.authHTTP, headers, account, ""); err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	prompt := "enter TestFlight 2FA code: "
	for attempt := range maxTestFlightAuthCodeAttempts {
		code, promptErr := verify(prompt)
		if promptErr != nil {
			return nil, storeauth.GrandSlamAccount{}, fmt.Errorf("failed to read TestFlight 2FA code: %w", promptErr)
		}

		code, codeErr := normalizeAuthCode(code)
		if codeErr != nil || code == "" {
			if attempt+1 == maxTestFlightAuthCodeAttempts {
				return nil, storeauth.GrandSlamAccount{}, ErrInvalidAuthCode
			}

			prompt = "invalid 2FA code, please try again: "

			continue
		}

		headers, account, err = t.verifyTestFlightGrandSlamCode(ctx, headers, account, email, password, code)
		if err == nil && account.VerificationToken == "" {
			return headers, account, nil
		}

		if attempt+1 == maxTestFlightAuthCodeAttempts {
			if err != nil {
				return nil, storeauth.GrandSlamAccount{}, err
			}

			return nil, storeauth.GrandSlamAccount{}, ErrInvalidAuthCode
		}

		prompt = "invalid 2FA code, please try again: "
	}

	return nil, storeauth.GrandSlamAccount{}, ErrAuthCodeRequired
}

func (t *appstore) verifyTestFlightGrandSlamCode(
	ctx context.Context,
	headers gohttp.Header,
	account storeauth.GrandSlamAccount,
	email string,
	password string,
	code string,
) (gohttp.Header, storeauth.GrandSlamAccount, error) {
	headers, err := t.accountHeaders(ctx)
	if err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	if err := storeauth.VerifyGrandSlam(ctx, t.authHTTP, headers, account, code); err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	headers, err = t.accountHeaders(ctx)
	if err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	account, err = storeauth.SignInGrandSlam(ctx, t.authHTTP, headers, email, password)
	if err != nil {
		return nil, storeauth.GrandSlamAccount{}, err
	}

	return headers, account, nil
}

func (t *appstore) accountHeaders(ctx context.Context) (gohttp.Header, error) {
	unlock, err := t.lockAuthState(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if t.keychain == nil {
		return nil, errors.New("keychain is not configured")
	}

	state, err := t.keychain.Get(accountAnisetteKeychainKey)
	if errors.Is(err, keyring.ErrKeyNotFound) || errors.Is(err, fs.ErrNotExist) {
		state = nil
	} else if err != nil {
		return nil, fmt.Errorf("read account machine state: %w", err)
	}

	headers, updated, err := storeauth.AccountHeaders(ctx, t.authHTTP, state)
	if err != nil {
		return nil, err
	}

	if err := t.keychain.Set(accountAnisetteKeychainKey, updated); err != nil {
		return nil, fmt.Errorf("save account machine state: %w", err)
	}

	return headers, nil
}

func (t *appstore) exchangeTestFlightStore(ctx context.Context, email string, account storeauth.GrandSlamAccount, headers gohttp.Header) (testFlightStoreSession, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return testFlightStoreSession{}, fmt.Errorf("create TestFlight cookie jar: %w", err)
	}

	client := *t.authHTTP
	client.Jar = jar
	client.CheckRedirect = func(*gohttp.Request, []*gohttp.Request) error { return gohttp.ErrUseLastResponse }

	bagURL := t.testFlightBagURL
	if bagURL == "" {
		bagURL = defaultTestFlightBagURL
	}

	request, err := gohttp.NewRequestWithContext(ctx, gohttp.MethodGet, bagURL, nil)
	if err != nil {
		return testFlightStoreSession{}, fmt.Errorf("create TestFlight Store bag request: %w", err)
	}

	response, err := client.Do(request)
	if err != nil {
		return testFlightStoreSession{}, fmt.Errorf("fetch TestFlight Store bag: %w", err)
	}

	data, err := readTestFlightStoreResponse(response)
	if err != nil {
		return testFlightStoreSession{}, err
	}

	var bag map[string]any
	if json.Unmarshal(data, &bag) != nil {
		if _, err = plist.Unmarshal(data, &bag); err != nil {
			return testFlightStoreSession{}, errors.New("decode TestFlight Store bag")
		}
	}

	if nested, ok := bag["urlBag"].(map[string]any); ok {
		bag = nested
	}

	config := SAPConfig{Version: 200}
	config.AuthEndpoint, _ = bag["authenticateAccount"].(string)
	config.SetupURL, _ = bag["sign-sap-setup"].(string)
	config.CertificateURL, _ = bag["sign-sap-setup-cert"].(string)

	if err := validateSAPConfig(config); err != nil {
		return testFlightStoreSession{}, err
	}

	// These unsigned bag fields must never direct the signer to another origin.
	for _, endpoint := range []struct{ raw, host, path string }{
		{config.SetupURL, "fpinit.itunes.apple.com", "/v1/signSapSetup/legacy"},
		{config.CertificateURL, "s.mzstatic.com", "/sap/setupCert.plist"},
	} {
		parsed, err := url.Parse(endpoint.raw)
		if err != nil || parsed.Scheme != "https" || parsed.Host != endpoint.host || parsed.Path != endpoint.path || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return testFlightStoreSession{}, errors.New("untrusted TestFlight Store signing endpoint")
		}
	}

	macAddr, err := t.machine.MacAddress()
	if err != nil {
		return testFlightStoreSession{}, fmt.Errorf("failed to get mac address: %w", err)
	}

	guid, hardware, err := machineIdentity(macAddr)
	if err != nil {
		return testFlightStoreSession{}, err
	}

	if t.actionSignerFactory == nil {
		return testFlightStoreSession{}, errors.New("SAP action signer is not configured")
	}

	signer, err := t.actionSignerFactory(config, hardware)
	if err != nil {
		return testFlightStoreSession{}, fmt.Errorf("initialize SAP action signer: %w", err)
	}
	defer func() { _ = signer.Close() }()

	body, err := plist.Marshal(map[string]any{
		"createSession": true, "credentialSource": 5, "guid": guid, "isSilentAuthentication": false,
		"password": account.PasswordToken, "rmp": "0", "appleId": email, "deviceOffersCheck": "true",
		"passwordSettings": map[string]string{"free": "always", "paid": "always"},
	}, plist.XMLFormat)
	if err != nil {
		return testFlightStoreSession{}, errors.New("encode TestFlight Store login")
	}
	defer clear(body)

	endpoint := config.AuthEndpoint

	for range maxAuthenticationRedirects {
		if !account.Expires.After(time.Now()) {
			return testFlightStoreSession{}, errors.New("TestFlight Store credential has expired")
		}

		proof, err := t.amdProof(ctx, endpoint, hardware)
		if err != nil {
			return testFlightStoreSession{}, err
		}

		signature, err := signer.Sign(body)
		if err != nil {
			return testFlightStoreSession{}, fmt.Errorf("sign TestFlight Store login: %w", err)
		}

		request, err := gohttp.NewRequestWithContext(ctx, gohttp.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return testFlightStoreSession{}, fmt.Errorf("create TestFlight Store login request: %w", err)
		}

		request.Header = headers.Clone()
		request.Header.Set("Content-Type", "application/x-apple-plist")
		request.Header.Set("User-Agent", TestFlightStoreUserAgent)
		request.Header.Set("X-Apple-Client-Application", "com.apple.TestFlight")
		request.Header.Set("X-DSID", account.ADSID)
		request.Header.Set("X-Apple-Tz", "0")
		request.Header.Set("X-Apple-ActionSignature", base64.StdEncoding.EncodeToString(signature))

		for name, value := range proof {
			request.Header.Set(name, value)
		}

		response, err := client.Do(request)
		if err != nil {
			return testFlightStoreSession{}, fmt.Errorf("authenticate TestFlight Store: %w", err)
		}

		if response.StatusCode == gohttp.StatusFound || response.StatusCode == gohttp.StatusTemporaryRedirect {
			_ = response.Body.Close()

			endpoint, err = resolveAuthenticationRedirect(endpoint, response.Header.Get("Location"))
			if err != nil {
				return testFlightStoreSession{}, err
			}

			continue
		}

		data, err := readTestFlightStoreResponse(response)
		if err != nil {
			return testFlightStoreSession{}, err
		}

		loginErr := validateTestFlightStoreLogin(data, account.DSID)
		clear(data)

		if loginErr != nil {
			return testFlightStoreSession{}, loginErr
		}

		storefront := response.Header.Get("X-Set-Apple-Store-Front")
		if storefront == "" {
			storefront = response.Header.Get("X-Apple-Store-Front")
		}

		if storefront == "" || strings.ContainsAny(storefront, "\r\n") {
			return testFlightStoreSession{}, errors.New("missing TestFlight Store storefront")
		}

		root, _ := url.Parse("https://apple.com/")

		cookies := make(map[string]string)
		for _, cookie := range jar.Cookies(root) {
			cookies[cookie.Name] = cookie.Value
		}

		if len(cookies) == 0 {
			return testFlightStoreSession{}, errors.New("missing TestFlight Store cookies")
		}

		return testFlightStoreSession{DSID: account.DSID, Storefront: storefront, Cookies: cookies}, nil
	}

	return testFlightStoreSession{}, errors.New("TestFlight Store redirect limit exceeded")
}

func (t *appstore) authenticateTestFlightSession(ctx context.Context, store testFlightStoreSession, deviceID string) (TestFlightSession, error) {
	vendorID, err := newTestFlightUUID()
	if err != nil {
		return TestFlightSession{}, err
	}

	body, err := json.Marshal(map[string]any{
		"deviceModel": "Mac", "deviceName": "ipatool", "dsId": json.Number(store.DSID),
		"deviceVendorId": strings.ToUpper(vendorID), "storeFrontIdentifier": strings.Split(store.Storefront, ",")[0],
		"storeCookies": store.Cookies,
	})
	if err != nil {
		return TestFlightSession{}, errors.New("encode TestFlight authentication")
	}
	defer clear(body)

	endpoint := t.testFlightOrigin() + "/v1/session/authenticate"

	proof, err := t.testFlightProof(ctx, endpoint)
	if err != nil {
		return TestFlightSession{}, err
	}

	request, err := gohttp.NewRequestWithContext(ctx, gohttp.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return TestFlightSession{}, fmt.Errorf("create TestFlight authentication request: %w", err)
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Language", "en-US")
	request.Header.Set("User-Agent", TestFlightStoreUserAgent)
	request.Header.Set("X-Apple-AMD-M", proof["X-Apple-AMD-M"])
	request.Header.Set("X-Apple-Store-Front", store.Storefront)
	request.Header.Set("X-Apple-Device-Model", "Mac")
	request.Header.Set("X-Apple-TA-Device", "Mac")
	request.Header.Set("X-Apple-TestFlight-iOS", "0")
	request.Header.Set("X-Apple-Rosetta-Available", "0")

	response, err := t.testFlightClientHTTP().Do(request)
	if err != nil {
		return TestFlightSession{}, fmt.Errorf("authenticate TestFlight: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode != gohttp.StatusOK {
		return TestFlightSession{}, fmt.Errorf("TestFlight authentication returned HTTP %d", response.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(response.Body, testFlightMaxResponse+1))
	if err != nil {
		return TestFlightSession{}, fmt.Errorf("read TestFlight authentication: %w", err)
	}
	defer clear(data)

	if len(data) > testFlightMaxResponse {
		return TestFlightSession{}, errors.New("TestFlight authentication response exceeds size limit")
	}

	session, err := decodeTestFlightSession(data)
	if err != nil {
		return TestFlightSession{}, err
	}

	session.DSID = store.DSID
	session.DeviceID = deviceID

	return session, nil
}

func decodeTestFlightSession(data []byte) (TestFlightSession, error) {
	var result struct {
		Data struct {
			SessionID string `json:"sessionId"`
			AccountID string `json:"accountId"`
		} `json:"data"`
	}
	if err := decodeTestFlightResponse(data, &result); err != nil {
		return TestFlightSession{}, err
	}

	if !validTestFlightSessionID(result.Data.SessionID) || !validTestFlightSessionID(result.Data.AccountID) {
		return TestFlightSession{}, errors.New("invalid TestFlight authentication session")
	}

	return TestFlightSession{SessionID: result.Data.SessionID, AccountID: result.Data.AccountID}, nil
}

func validateTestFlightStoreLogin(data []byte, dsid string) error {
	var result struct {
		Status        *int   `plist:"status"`
		DSID          string `plist:"dsPersonId"`
		PasswordToken string `plist:"passwordToken"`
	}
	if _, err := plist.Unmarshal(data, &result); err != nil {
		return errors.New("decode TestFlight Store login")
	}

	if result.Status == nil || *result.Status != 0 || result.DSID != dsid || result.PasswordToken == "" {
		return errors.New("TestFlight Store login rejected")
	}

	return nil
}

func readTestFlightStoreResponse(response *gohttp.Response) ([]byte, error) {
	defer response.Body.Close()

	if response.StatusCode != gohttp.StatusOK {
		return nil, fmt.Errorf("TestFlight Store returned HTTP %d", response.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("read TestFlight Store response: %w", err)
	}

	if len(data) > 1<<20 {
		return nil, errors.New("TestFlight Store response exceeds size limit")
	}

	return data, nil
}
