package appstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // TestFlight's protocol requires SHA-1.
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	gohttp "net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/byteness/keyring"
)

const (
	defaultTestFlightAPIOrigin    = "https://testflight.apple.com"
	testFlightMaxResponse         = 10 << 20
	testFlightDeviceModel         = "iPhone19,4"
	testFlightUA                  = "Oasis/4.4.1 iOS/27.2.1 model/" + testFlightDeviceModel
	testFlightSessionKeychainKey  = "testflight-session-v1"
	accountAnisetteKeychainKey    = "anisette-account-v2"
	testFlightRequestDigestSuffix = "LWzxL71nAUJTbK9X54DDQU5KC6oTcBFuibEJXIZglPRkhCSmh68PREebiNDZXctOKXpIcOfbnndI2FjMveKfRYOLPfYFRTgua1vg"
)

var ErrTestFlightSessionExpired = errors.New("TestFlight session expired")

type TestFlightSession struct {
	DSID      string `json:"dsid,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	DeviceID  string `json:"deviceId,omitempty"`
}

func newTestFlightHTTPClient() *gohttp.Client {
	return &gohttp.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(_ *gohttp.Request, _ []*gohttp.Request) error {
			return gohttp.ErrUseLastResponse
		},
	}
}

func (t *appstore) testFlightClientHTTP() *gohttp.Client {
	if t.testFlightHTTP != nil {
		return t.testFlightHTTP
	}

	return newTestFlightHTTPClient()
}

func (t *appstore) testFlightOrigin() string {
	if t.testFlightAPIBaseURL != "" {
		return strings.TrimRight(t.testFlightAPIBaseURL, "/")
	}

	return defaultTestFlightAPIOrigin
}

func (t *appstore) testFlightProof(ctx context.Context, endpoint string) (map[string]string, error) {
	if t.testFlightAMD != nil {
		return t.testFlightAMD(ctx, endpoint)
	}

	return t.testFlightAMDProof(ctx, endpoint)
}

func (t *appstore) loadTestFlightSession(expectedDSID string) (TestFlightSession, error) {
	if t.keychain == nil {
		return TestFlightSession{}, errors.New("keychain is not configured")
	}

	encoded, err := t.keychain.Get(testFlightSessionKeychainKey)
	if errors.Is(err, keyring.ErrKeyNotFound) || errors.Is(err, fs.ErrNotExist) {
		return TestFlightSession{}, ErrTestFlightSessionExpired
	}

	if err != nil {
		return TestFlightSession{}, fmt.Errorf("failed to get TestFlight session: %w", err)
	}

	var session TestFlightSession
	if err := json.Unmarshal(encoded, &session); err != nil {
		return TestFlightSession{}, ErrTestFlightSessionExpired
	}

	if session.SessionID == "" || session.AccountID == "" || !validTestFlightSessionID(session.SessionID) || !validTestFlightSessionID(session.AccountID) {
		return TestFlightSession{}, ErrTestFlightSessionExpired
	}

	if expectedDSID != "" && session.DSID != expectedDSID {
		return TestFlightSession{}, ErrTestFlightSessionExpired
	}

	return session, nil
}

func (t *appstore) saveTestFlightSession(session TestFlightSession) error {
	if t.keychain == nil {
		return errors.New("keychain is not configured")
	}

	data, err := json.Marshal(session)
	if err != nil {
		return fmt.Errorf("failed to marshal TestFlight session: %w", err)
	}

	if err := t.keychain.Set(testFlightSessionKeychainKey, data); err != nil {
		return fmt.Errorf("failed to save TestFlight session in keychain: %w", err)
	}

	return nil
}

func resolveTestFlightDeviceID(override, saved string) (string, error) {
	override = strings.TrimSpace(override)
	if override != "" {
		if _, err := testFlightHardwareID(override); err != nil {
			return "", err
		}

		return strings.ToLower(override), nil
	}

	saved = strings.TrimSpace(saved)
	if saved != "" {
		if _, err := testFlightHardwareID(saved); err == nil {
			return strings.ToLower(saved), nil
		}
	}

	var identity [20]byte
	if _, err := rand.Read(identity[:]); err != nil {
		return "", fmt.Errorf("create TestFlight download identity: %w", err)
	}

	return hex.EncodeToString(identity[:]), nil
}

func testFlightHardwareID(deviceID string) ([]byte, error) {
	if len(deviceID) != 40 || strings.ContainsAny(deviceID, "\r\n") {
		return nil, errors.New("TestFlight device UDID must contain 40 hexadecimal digits")
	}

	hardwareID, err := hex.DecodeString(deviceID)
	if err != nil {
		return nil, errors.New("TestFlight device UDID must contain 40 hexadecimal digits")
	}

	return hardwareID, nil
}

func validateTestFlightAccount(acc Account) error {
	if dsid, err := strconv.ParseUint(acc.DirectoryServicesID, 10, 64); err != nil || dsid == 0 {
		return errors.New("TestFlight requires a numeric App Store account identifier")
	}

	if acc.StoreFront == "" {
		return errors.New("TestFlight requires an App Store storefront")
	}

	return nil
}

func (t *appstore) testFlightSend(ctx context.Context, acc Account, session TestFlightSession, method, path string, payload any, output any) error {
	if err := validateTestFlightAccount(acc); err != nil {
		return err
	}

	if session.SessionID == "" || session.AccountID == "" {
		return ErrTestFlightSessionExpired
	}

	if ctx == nil {
		ctx = context.Background()
	}

	endpoint := t.testFlightOrigin() + path

	requestID, err := newTestFlightUUID()
	if err != nil {
		return err
	}

	var body []byte
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode TestFlight request: %w", err)
		}
	}

	request, err := gohttp.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create TestFlight request: %w", err)
	}

	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Language", "en")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", testFlightUA)
	request.Header.Set("X-Apple-Device-Model", testFlightDeviceModel)
	request.Header.Set("X-Apple-TA-Device", testFlightDeviceModel)
	request.Header.Set("X-Apple-Store-Front", acc.StoreFront)
	request.Header.Set("X-Request-Id", requestID)
	request.Header.Set("X-Session-Id", session.SessionID)
	request.Header.Set("X-Session-Digest", testFlightSessionDigest(session.SessionID, requestID, acc.DirectoryServicesID, testFlightRequestDigestSuffix))

	proof, err := t.testFlightProof(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("prepare TestFlight request: %w", err)
	}

	for name, value := range proof {
		request.Header.Set(name, value)
	}

	response, err := t.testFlightClientHTTP().Do(request)
	if err != nil {
		return fmt.Errorf("send TestFlight request: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode == gohttp.StatusUnauthorized || response.StatusCode == gohttp.StatusForbidden {
		return ErrTestFlightSessionExpired
	}

	data, err := io.ReadAll(io.LimitReader(response.Body, testFlightMaxResponse+1))
	if err != nil {
		return fmt.Errorf("read TestFlight response: %w", err)
	}

	if len(data) > testFlightMaxResponse {
		return errors.New("TestFlight response is unexpectedly large")
	}

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return testFlightResponseError(response.StatusCode, data)
	}

	return decodeTestFlightResponse(data, output)
}

func decodeTestFlightResponse(data []byte, output any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 && output == nil {
		return nil
	}

	var envelope struct {
		Data     json.RawMessage `json:"data"`
		Error    json.RawMessage `json:"error"`
		Messages []struct {
			Type        string `json:"type"`
			MessageType string `json:"messageType"`
		} `json:"messages"`
	}
	if len(data) == 0 || data[0] != '{' || json.Unmarshal(data, &envelope) != nil {
		return errors.New("decode TestFlight response: invalid API envelope")
	}

	apiError := string(bytes.TrimSpace(envelope.Error))
	if apiError != "" && apiError != "null" && apiError != "false" {
		return errors.New("TestFlight reported an API error")
	}

	for _, message := range envelope.Messages {
		if strings.EqualFold(message.Type, "error") || strings.EqualFold(message.MessageType, "error") {
			return errors.New("TestFlight reported an API error")
		}
	}

	if output == nil {
		return nil
	}

	if len(envelope.Data) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Data), []byte("null")) {
		return errors.New("TestFlight response is missing data")
	}

	if err := json.Unmarshal(data, output); err != nil {
		return fmt.Errorf("decode TestFlight response: %w", err)
	}

	return nil
}

func testFlightSessionDigest(sessionID, requestID, dsid, suffix string) string {
	digest := sha1.Sum([]byte(sessionID + requestID + dsid + suffix)) //nolint:gosec // TestFlight's protocol requires SHA-1.

	return hex.EncodeToString(digest[:])
}

func testFlightResponseError(status int, body []byte) error {
	var response struct {
		Messages []struct {
			Code string `json:"code"`
		} `json:"messages"`
	}

	_ = json.Unmarshal(body, &response)

	codes := make([]string, 0, len(response.Messages))
	for _, message := range response.Messages {
		code := strings.TrimSpace(message.Code)
		if code != "" && len(code) <= 128 && !strings.ContainsAny(code, "\r\n") {
			codes = append(codes, code)
		}
	}

	if len(codes) != 0 {
		return fmt.Errorf("TestFlight returned HTTP %d (%s)", status, strings.Join(codes, ", "))
	}

	return fmt.Errorf("TestFlight returned HTTP %d", status)
}

func validTestFlightSessionID(value string) bool {
	if value == "" || len(value) > 4096 {
		return false
	}

	for i := range len(value) {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}

	return true
}

func newTestFlightUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate request identifier: %w", err)
	}

	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return strings.ToUpper(fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])), nil
}

func testFlightAccountPath(accountID string) string {
	return "/v2/accounts/" + url.PathEscape(accountID)
}
