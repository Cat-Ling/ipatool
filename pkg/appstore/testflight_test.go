package appstore

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	gohttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/byteness/keyring"
	"github.com/majd/ipatool/v2/pkg/keychain"
	"github.com/majd/ipatool/v2/pkg/util/operatingsystem"
	"go.uber.org/mock/gomock"
	"howett.net/plist"
)

type stubMacDecrypter struct {
	data []byte
}

func (s *stubMacDecrypter) Decrypt(_ context.Context, dst io.Writer, src io.Reader) (int64, error) {
	if s.data != nil {
		n, err := dst.Write(s.data)

		return int64(n), err
	}

	return io.Copy(dst, src)
}

func (s *stubMacDecrypter) Close() error { return nil }

func TestIsTestFlightAPIURL(t *testing.T) {
	for _, valid := range []string{
		"https://testflight.apple.com/v1/session/authenticate",
		"https://testflight.apple.com/v4/accounts/abc/apps",
		"https://testflight.apple.com/v3/accounts/abc/apps?allDetailsCount=10000",
		"https://testflight.apple.com/v4/accounts/abc/apps?allDetailsCount=100",
		"https://testflight.apple.com/v2/accounts/abc/apps/1/builds/2/install",
		"https://testflight.apple.com:443/v3/accounts/abc/ru/CODE",
	} {
		if !isTestFlightAPIURL(valid) {
			t.Errorf("isTestFlightAPIURL(%q) = false, want true", valid)
		}
	}

	for _, invalid := range []string{
		"http://testflight.apple.com/v1/session/authenticate",
		"https://example.com/v1/session/authenticate",
		"https://testflight.apple.com/v0/accounts/a/apps",
		"https://testflight.apple.com/v4/accounts/a/apps?foo=bar",
		"https://testflight.apple.com/v3/accounts/abc/apps?",
		"https://testflight.apple.com/v3/accounts/abc/apps?allDetailsCount=",
		"https://testflight.apple.com/v3/accounts/abc/apps?allDetailsCount=abc",
		"https://testflight.apple.com/v3/accounts/abc/apps?allDetailsCount=0",
		"https://testflight.apple.com/v3/accounts/abc/apps?allDetailsCount=100&foo=bar",
		"https://testflight.apple.com/v4/accounts/a/apps#frag",
		"https://user@testflight.apple.com/v4/accounts/a/apps",
		"https://testflight.apple.com:8443/v4/accounts/a/apps",
		"https://testflight.apple.com/other/path",
	} {
		if isTestFlightAPIURL(invalid) {
			t.Errorf("isTestFlightAPIURL(%q) = true, want false", invalid)
		}
	}
}

func TestTestFlightSessionDigest(t *testing.T) {
	got := testFlightSessionDigest("example-session", "example-request", "123", "example-suffix")
	if got != "d4c015bd6ce3077426c371f042ce57bec452933c" {
		t.Fatalf("testFlightSessionDigest() = %q", got)
	}

	// Calculated independently from TestFlightServices 4.4.1's NSString format.
	native := testFlightSessionDigest("example-session", "00000000-0000-4000-8000-000000000001", "12345", testFlightRequestDigestSuffix)
	if native != "87432f2cecb8a6c1abba83c6e5b17e3e55a6deee" {
		t.Fatalf("native digest = %q", native)
	}
}

func TestNewTestFlightUUID(t *testing.T) {
	got, err := newTestFlightUUID()
	if err != nil {
		t.Fatal(err)
	}

	if !regexp.MustCompile(`^[0-9A-F]{8}-[0-9A-F]{4}-4[0-9A-F]{3}-[89AB][0-9A-F]{3}-[0-9A-F]{12}$`).MatchString(got) {
		t.Fatalf("newTestFlightUUID() = %q", got)
	}
}

func TestTestFlightHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var forwarded atomic.Bool

	target := httptest.NewServer(gohttp.HandlerFunc(func(gohttp.ResponseWriter, *gohttp.Request) {
		forwarded.Store(true)
	}))
	defer target.Close()

	server := httptest.NewServer(gohttp.HandlerFunc(func(w gohttp.ResponseWriter, r *gohttp.Request) {
		if r.Header.Get("X-Session-Id") != "example-session" {
			t.Error("source request lost X-Session-Id")
		}

		gohttp.Redirect(w, r, target.URL, gohttp.StatusTemporaryRedirect)
	}))
	defer server.Close()

	req, err := gohttp.NewRequest(gohttp.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("X-Session-Id", "example-session")

	res, err := newTestFlightHTTPClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if res.StatusCode != gohttp.StatusTemporaryRedirect || forwarded.Load() {
		t.Fatal("TestFlight headers were forwarded through a redirect")
	}
}

func TestDecodeTestFlightResponse(t *testing.T) {
	for _, test := range []struct {
		name, body      string
		read, wantError bool
	}{
		{"read data", `{"data":{"name":"Example"},"error":false}`, true, false},
		{"accepted", `{}`, false, false},
		{"empty acknowledgement", ``, false, false},
		{"rejected acknowledgement", `{"error":true}`, false, true},
		{"rejected read", `{"data":{"name":"Example"},"error":{"code":"rejected"}}`, true, true},
		{"error message", `{"messages":[{"messageType":"ERROR"}]}`, false, true},
		{"alternate error message", `{"messages":[{"type":"error"}]}`, false, true},
		{"missing data", `{}`, true, true},
		{"null data", `{"data":null}`, true, true},
		{"invalid response", `not JSON`, false, true},
		{"null response", `null`, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var (
				output struct {
					Data struct {
						Name string `json:"name"`
					} `json:"data"`
				}
				target any
			)
			if test.read {
				target = &output
			}

			err := decodeTestFlightResponse([]byte(test.body), target)
			if (err != nil) != test.wantError {
				t.Fatalf("got error %v", err)
			}

			if err == nil && test.read && output.Data.Name != "Example" {
				t.Fatal("response data not decoded")
			}
		})
	}
}

func TestDecodeTestFlightSession(t *testing.T) {
	for _, test := range []struct {
		name, body string
		wantError  bool
	}{
		{"authenticated", `{"data":{"sessionId":"example-session","accountId":"example-account"},"error":false}`, false},
		{"missing session", `{"data":{"accountId":"example-account"}}`, true},
		{"missing account", `{"data":{"sessionId":"example-session"}}`, true},
		{"invalid header value", `{"data":{"sessionId":"example\nsession","accountId":"example-account"}}`, true},
		{"error envelope", `{"data":{"sessionId":"example-session","accountId":"example-account"},"error":true}`, true},
		{"malformed", `not JSON`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			session, err := decodeTestFlightSession([]byte(test.body))
			if (err != nil) != test.wantError {
				t.Fatalf("got error %v", err)
			}

			if err == nil && (session.SessionID != "example-session" || session.AccountID != "example-account") {
				t.Fatal("wrong session decoded")
			}
		})
	}
}

func TestParseTestFlightPublicLink(t *testing.T) {
	for _, input := range []string{
		"FAKE1234",
		" https://testflight.apple.com/join/FAKE1234 ",
		"itms-beta://testflight.apple.com/join/FAKE1234",
	} {
		code, err := ParseTestFlightPublicLink(input)
		if err != nil || code != "FAKE1234" {
			t.Errorf("ParseTestFlightPublicLink(%q) = %q, %v", input, code, err)
		}
	}

	for _, input := range []string{
		"",
		"not-a-code",
		"https://example.com/join/FAKE1234",
		"https://testflight.apple.com.evil.example/join/FAKE1234",
		"https://testflight.apple.com/join/FAKE1234/extra",
		"https://testflight.apple.com/join/FAKE1234?accept=true",
	} {
		if _, err := ParseTestFlightPublicLink(input); err == nil {
			t.Errorf("ParseTestFlightPublicLink(%q) succeeded", input)
		}
	}
}

func TestTestFlightPublicLinkHelpers(t *testing.T) {
	if err := (TestFlightPublicLink{Status: TestFlightPublicLinkOpen}).AvailabilityError(); err != nil {
		t.Fatal(err)
	}

	for _, status := range []string{TestFlightPublicLinkFull, TestFlightPublicLinkDisabled, TestFlightPublicLinkNoBuilds, TestFlightPublicLinkWithdrawn, TestFlightPublicLinkMissingApp, TestFlightPublicLinkInvalid} {
		if err := (TestFlightPublicLink{Status: status}).AvailabilityError(); err == nil {
			t.Errorf("status %q was treated as available", status)
		}
	}

	link, err := normalizeTestFlightPublicLink(TestFlightPublicLink{
		Status: TestFlightPublicLinkOpen,
		App: TestFlightPublicLinkApp{
			ID:   1_000_000_000,
			Name: "Example App",
			Platforms: []TestFlightPublicLinkPlatform{{
				Build: TestFlightPublicLinkBuild{
					ProviderName:         "Example Developer",
					CompatibilityMessage: "Requires iOS 17.0 or later.",
				},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if link.App.ProviderName != "Example Developer" {
		t.Fatalf("provider = %q", link.App.ProviderName)
	}

	if got := link.CompatibilityWarning(); got != "Requires iOS 17.0 or later." {
		t.Fatalf("warning = %q", got)
	}

	link.App.Platforms = append(link.App.Platforms, TestFlightPublicLinkPlatform{Build: TestFlightPublicLinkBuild{Compatible: true}})
	if got := link.CompatibilityWarning(); got != "" {
		t.Fatalf("warning with compatible platform = %q", got)
	}

	if _, err := normalizeTestFlightPublicLink(TestFlightPublicLink{
		Status: TestFlightPublicLinkOpen,
		App:    TestFlightPublicLinkApp{ID: 100, Name: "Bad\x1b[31m", ProviderName: "Dev"},
	}); err == nil {
		t.Fatal("accepted control characters")
	}
}

func TestTestFlightVersionAndBuildSelection(t *testing.T) {
	versions := []TestFlightVersion{{Name: "1.0.1"}, {Name: "1.0.0"}}

	latest, err := selectTestFlightVersion(versions, "")
	if err != nil || latest != "1.0.1" {
		t.Fatalf("latest = %q, %v", latest, err)
	}

	selected, err := selectTestFlightVersion(versions, " 1.0.0 ")
	if err != nil || selected != "1.0.0" {
		t.Fatalf("selected = %q, %v", selected, err)
	}

	if _, err := selectTestFlightVersion(versions, "1.2.0"); err == nil {
		t.Fatal("selected an unavailable version")
	}

	builds := []testFlightBuild{
		{ID: 10, UploadDate: "2026-11-18T12:00:00Z"},
		{ID: 30, UploadDate: "2026-11-19T12:00:00Z"},
		{ID: 20, UploadDate: "2026-11-17T12:00:00Z", Latest: true},
	}

	if got := newestTestFlightBuild(builds, "1.0.0"); got.ID != 20 {
		t.Fatalf("build = %d, want 20", got.ID)
	}

	builds[2].Latest = false
	builds = append(builds, testFlightBuild{ID: 40, UploadDate: "invalid"})

	if got := newestTestFlightBuild(builds, "1.0.0"); got.ID != 30 {
		t.Fatalf("build = %d, want 30", got.ID)
	}
}

func TestParseTestFlightInstallData(t *testing.T) {
	sinf, err := plist.Marshal(testFlightSinfEnvelope{Sinfs: []Sinf{{ID: 7, Data: []byte{1, 2, 3}}}}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	dpInfo := bytes.Repeat([]byte{4}, 88)

	ticket, identity, err := parseTestFlightInstallData(testFlightInstallData{
		ITunesMetadata: map[string]any{"betaExternalVersionId": int64(123)},
		Framework: testFlightFramework{
			BundleID:     "com.example.beta",
			Version:      "2.3.0",
			BuildVersion: "9",
		},
		Packages: testFlightPackages{Full: testFlightFullPackage{
			URL:         "https://iosapps.itunes.apple.com/path/app.ipa?token=secret",
			Sinf:        string(sinf),
			DPInfo:      base64.StdEncoding.EncodeToString(dpInfo),
			PackageSize: 456,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if identity.BundleID != "com.example.beta" || ticket.Metadata["bundleShortVersionString"] != "2.3.0" {
		t.Fatalf("unexpected identity %#v / metadata %#v", identity, ticket.Metadata)
	}

	if len(ticket.Sinfs) != 1 || ticket.Sinfs[0].ID != 7 {
		t.Fatalf("sinfs = %#v", ticket.Sinfs)
	}

	if !bytes.Equal(ticket.DPInfo, dpInfo) {
		t.Fatal("dpInfo mismatch")
	}

	if _, _, err := parseTestFlightInstallData(testFlightInstallData{
		Framework: testFlightFramework{BundleID: "com.example.beta", Version: "2.3.0", BuildVersion: "9"},
		Packages: testFlightPackages{Full: testFlightFullPackage{
			URL:  "https://iosapps.itunes.apple.com/path/app.ipa?token=secret",
			Sinf: string(sinf),
		}},
	}); err == nil {
		t.Fatal("accepted missing dpInfo")
	}

	if _, _, err := parseTestFlightInstallData(testFlightInstallData{
		URL: "https://example.com/app.ipa?token=secret",
	}); err == nil {
		t.Fatal("accepted untrusted package URL")
	}
}

func TestValidateTestFlightStoreLoginAndResponse(t *testing.T) {
	for _, test := range []struct {
		name      string
		change    func(map[string]any)
		wantError bool
	}{
		{name: "ok"},
		{name: "wrong dsid", wantError: true, change: func(v map[string]any) { v["dsPersonId"] = "67890" }},
		{name: "missing status", wantError: true, change: func(v map[string]any) { delete(v, "status") }},
		{name: "nonzero status", wantError: true, change: func(v map[string]any) { v["status"] = 1 }},
		{name: "missing token", wantError: true, change: func(v map[string]any) { delete(v, "passwordToken") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := map[string]any{"status": 0, "dsPersonId": "12345", "passwordToken": "secret-token"}
			if test.change != nil {
				test.change(values)
			}

			data, err := plist.Marshal(values, plist.XMLFormat)
			if err != nil {
				t.Fatal(err)
			}

			err = validateTestFlightStoreLogin(data, "12345")
			if (err != nil) != test.wantError {
				t.Fatalf("got error %v", err)
			}

			if err != nil && strings.Contains(err.Error(), "secret-token") {
				t.Fatal("token leaked into error")
			}
		})
	}

	if _, err := readTestFlightStoreResponse(&gohttp.Response{StatusCode: gohttp.StatusForbidden, Body: io.NopCloser(strings.NewReader("private"))}); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestTestFlightSessionInfoAndDSIDMismatch(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	kc := keychain.NewMockKeychain(ctrl)
	store := &appstore{keychain: kc}

	sessionJSON, err := json.Marshal(TestFlightSession{
		DSID:      "12345",
		SessionID: "sess-1",
		AccountID: "acct-1",
		DeviceID:  strings.Repeat("a", 40),
	})
	if err != nil {
		t.Fatal(err)
	}

	kc.EXPECT().Get(testFlightSessionKeychainKey).Return(sessionJSON, nil)

	out, err := store.TestFlightSessionInfo(TestFlightSessionInfoInput{
		Account: Account{DirectoryServicesID: "12345"},
	})
	if err != nil || out.Session.AccountID != "acct-1" {
		t.Fatalf("got %#v, %v", out, err)
	}

	kc.EXPECT().Get(testFlightSessionKeychainKey).Return(sessionJSON, nil)

	if _, err := store.TestFlightSessionInfo(TestFlightSessionInfoInput{
		Account: Account{DirectoryServicesID: "99999"},
	}); !errors.Is(err, ErrTestFlightSessionExpired) {
		t.Fatalf("got %v, want ErrTestFlightSessionExpired", err)
	}

	kc.EXPECT().Remove(testFlightSessionKeychainKey).Return(keyring.ErrKeyNotFound)
	kc.EXPECT().Remove(accountAnisetteKeychainKey).Return(nil)
	kc.EXPECT().Remove("anisette-account-v1").Return(keyring.ErrKeyNotFound)

	if err := store.TestFlightRevoke(); err != nil {
		t.Fatalf("TestFlightRevoke() failed: %v", err)
	}
}

func TestTestFlightCatalogAndLinkEndpoints(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	kc := keychain.NewMockKeychain(ctrl)
	sessionJSON, _ := json.Marshal(TestFlightSession{
		DSID:      "12345",
		SessionID: "sess-1",
		AccountID: "acct-1",
		DeviceID:  strings.Repeat("0", 40),
	})
	kc.EXPECT().Get(testFlightSessionKeychainKey).Return(sessionJSON, nil).AnyTimes()

	var accepted bool

	server := httptest.NewServer(gohttp.HandlerFunc(func(w gohttp.ResponseWriter, r *gohttp.Request) {
		if r.Header.Get("X-Session-Id") != "sess-1" || r.Header.Get("X-Apple-AMD-M") != "proof-value" {
			t.Errorf("missing TestFlight headers on %s %s", r.Method, r.URL.Path)
		}

		switch r.Method + " " + r.URL.Path {
		case "GET /v3/accounts/acct-1/apps":
			w.WriteHeader(gohttp.StatusNotFound)
		case "GET /v4/accounts/acct-1/apps":
			_, _ = w.Write([]byte(`{"data":{"apps":[{"appId":2,"name":"B","developerName":"DevB"},{"appId":1,"name":"A","developerName":"DevA"}]}}`))
		case "GET /v2/accounts/acct-1/apps/1/platforms/ios/trains":
			_, _ = w.Write([]byte(`{"data":[{"trainVersion":"2.0.0"},{"trainVersion":" 2.0.0 "},{"trainVersion":"1.0.0"}]}`))
		case "GET /v3/accounts/acct-1/ru/CODE123":
			_, _ = w.Write([]byte(`{"data":{"status":"OPEN","app":{"appAdamId":1,"name":"Beta","providerName":"DevA"}}}`))
		case "PUT /v3/accounts/acct-1/ru/CODE123":
			accepted = true

			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(gohttp.StatusNotFound)
		}
	}))
	defer server.Close()

	store := &appstore{
		keychain:             kc,
		testFlightHTTP:       server.Client(),
		testFlightAPIBaseURL: server.URL,
		testFlightAMD: func(context.Context, string) (map[string]string, error) {
			return map[string]string{"X-Apple-AMD-M": "proof-value"}, nil
		},
	}
	acc := Account{DirectoryServicesID: "12345", StoreFront: "143441-1,29"}

	appsOut, err := store.TestFlightListApps(TestFlightListAppsInput{Account: acc})
	if err != nil || len(appsOut.Apps) != 2 || appsOut.Apps[0].ID != 1 {
		t.Fatalf("apps = %#v, err = %v", appsOut.Apps, err)
	}

	versionsOut, err := store.TestFlightListVersions(TestFlightListVersionsInput{Account: acc, AppID: 1})
	if err != nil || len(versionsOut.Versions) != 2 || versionsOut.Versions[0].Name != "2.0.0" {
		t.Fatalf("versions = %#v, err = %v", versionsOut.Versions, err)
	}

	linkOut, err := store.TestFlightResolvePublicLink(TestFlightPublicLinkInput{Account: acc, Link: "https://testflight.apple.com/join/CODE123"})
	if err != nil || linkOut.Link.Status != TestFlightPublicLinkOpen || linkOut.Link.App.ID != 1 {
		t.Fatalf("link = %#v, err = %v", linkOut.Link, err)
	}

	if err := store.TestFlightAcceptPublicLink(TestFlightPublicLinkInput{Account: acc, Link: "CODE123"}); err != nil || !accepted {
		t.Fatalf("accept err = %v, accepted = %v", err, accepted)
	}
}

func testFlightSampleIPA(t *testing.T, bundleID, version string) []byte {
	t.Helper()

	infoPlist, err := plist.Marshal(map[string]any{
		"CFBundleIdentifier":         bundleID,
		"CFBundleShortVersionString": version,
		"CFBundleExecutable":         "Example",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	manifestPlist, err := plist.Marshal(map[string]any{
		"SinfPaths": []string{"SC_Info/Example.sinf"},
	}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	return buildAppleLZFSEZIP(t, map[string][]byte{
		"Payload/Example.app/Info.plist":             infoPlist,
		"Payload/Example.app/SC_Info/Manifest.plist": manifestPlist,
		"Payload/Example.app/Example":                []byte("binary"),
	})
}

func TestPublishTestFlightPackageSafety(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "prepared.ipa")
	output := filepath.Join(dir, "output.ipa")
	victim := filepath.Join(dir, "victim")

	old := testFlightSampleIPA(t, "com.example.beta", "1.0.0")
	if err := os.WriteFile(output, old, 0o600); err != nil {
		t.Fatal(err)
	}

	mismatch := testFlightSampleIPA(t, "com.example.beta", "2.0.0")
	if err := os.WriteFile(source, mismatch, 0o600); err != nil {
		t.Fatal(err)
	}

	identity := testFlightFramework{BundleID: "com.example.beta", Version: "1.0.0", BuildVersion: "1"}
	if err := publishTestFlightPackage(source, output, identity); err == nil {
		t.Fatal("published mismatched IPA")
	}

	got, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(got, old) {
		t.Fatal("existing IPA was modified on failure")
	}

	if err := os.Remove(output); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(victim, output); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if err := os.WriteFile(source, old, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := publishTestFlightPackage(source, output, identity); err != nil {
		t.Fatalf("publishTestFlightPackage() failed: %v", err)
	}

	victimGot, err := os.ReadFile(victim)
	if err != nil || string(victimGot) != "untouched" {
		t.Fatal("followed destination symlink")
	}

	stat, err := os.Lstat(output)
	if err != nil || !stat.Mode().IsRegular() {
		t.Fatal("output is not a regular file")
	}
}

func TestCompleteTestFlightDownloadWithLZFSEPackage(t *testing.T) {
	ipaBytes := testFlightSampleIPA(t, "com.example.beta", "2.3.0")
	cdn := httptest.NewServer(gohttp.HandlerFunc(func(w gohttp.ResponseWriter, r *gohttp.Request) {
		_, _ = w.Write([]byte("encrypted-bytes"))
	}))
	defer cdn.Close()

	dir := t.TempDir()
	outPath := filepath.Join(dir, "beta.ipa")

	store := &appstore{
		os:         operatingsystem.New(),
		httpClient: newDownloadTestClient(),
		macDecrypterFactory: func(context.Context, []byte, []byte) (macPackageDecrypter, error) {
			return &stubMacDecrypter{data: ipaBytes}, nil
		},
	}
	ticket := testFlightInstallTicket{
		URL:        cdn.URL + "/app.ipa",
		Sinfs:      []Sinf{{ID: 1, Data: []byte("sinf-data")}},
		Metadata:   map[string]any{"bundleIdentifier": "com.example.beta", "bundleShortVersionString": "2.3.0"},
		DPInfo:     bytes.Repeat([]byte{4}, 88),
		HardwareID: bytes.Repeat([]byte{1}, 20),
	}
	identity := testFlightFramework{BundleID: "com.example.beta", Version: "2.3.0", BuildVersion: "9"}

	if err := store.completeTestFlightDownload(context.Background(), Account{Email: "tester@example.com"}, ticket, identity, outPath, nil, true); err != nil {
		t.Fatalf("completeTestFlightDownload() failed: %v", err)
	}

	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()

	var hasSinf, hasMeta bool
	for _, f := range zr.File {
		switch f.Name {
		case "Payload/Example.app/SC_Info/Example.sinf":
			hasSinf = true
		case "iTunesMetadata.plist":
			hasMeta = true
		}
	}

	if !hasSinf || !hasMeta {
		t.Fatalf("missing expected entries: hasSinf=%v hasMeta=%v", hasSinf, hasMeta)
	}
}

func TestParseTestFlightBulkDetailsAndFallback(t *testing.T) {
	v3JSON := []byte(`{
		"data": [{
			"appAdamId": 6748359707,
			"name": "Beta App",
			"providerName": "Acme Dev",
			"shareUrl": "https://testflight.apple.com/join/ABCD1234",
			"platforms": [{
				"name": "ios",
				"build": {
					"id": 9988,
					"bundleId": "com.example.beta",
					"cfBundleShortVersion": "2.4.0",
					"cfBundleVersion": "42",
					"releaseDate": "2026-12-01T10:00:00Z",
					"expiration": "2027-03-01T10:00:00Z",
					"fileSize": 12345678,
					"description": "Beta description",
					"compatibilityMessage": "Requires iOS 16.0 or later",
					"supportEmail": "beta@example.com",
					"privacyPolicyUrl": "https://example.com/privacy",
					"framework": {
						"testNotes": {"en-US": "Test the new search tab"}
					},
					"deviceFamilyInfo": [{"name": "iPhone"}, {"name": "iPad"}],
					"iconSet": [{
						"iconType": "largeApp",
						"iconAsset": {
							"URLTemplate": "https://is1-ssl.mzstatic.com/image/thumb/Purple/{w}x{h}{c}.{f}"
						}
					}]
				}
			}]
		}]
	}`)

	apps := parseTestFlightAppsPayload(v3JSON)
	if len(apps) != 1 {
		t.Fatalf("expected 1 app, got %d", len(apps))
	}
	a := apps[0]
	if a.ID != 6748359707 || a.BundleID != "com.example.beta" || a.Version != "2.4.0" || a.BuildVersion != "42" || a.BuildID != 9988 {
		t.Fatalf("unexpected parsed app identity: %+v", a)
	}
	if a.IconURL != "https://is1-ssl.mzstatic.com/image/thumb/Purple/512x512bb.png" {
		t.Fatalf("unexpected resolved icon URL: %q", a.IconURL)
	}
	if a.WhatsNew != "Test the new search tab" || a.Description != "Beta description" || a.FileSizeBytes != 12345678 {
		t.Fatalf("unexpected metadata fields: %+v", a)
	}
	if len(a.SupportedDevices) != 2 || len(a.Platforms) != 1 || a.Platforms[0] != "ios" {
		t.Fatalf("unexpected devices/platforms: %+v / %+v", a.SupportedDevices, a.Platforms)
	}

	v4JSON := []byte(`{"data":{"apps":[{"appId":12345,"name":"Minimal","developerName":"Dev"}]}}`)
	fallback := parseTestFlightAppsPayload(v4JSON)
	if len(fallback) != 1 || fallback[0].ID != 12345 || fallback[0].Name != "Minimal" || fallback[0].DeveloperName != "Dev" {
		t.Fatalf("unexpected v4 fallback parse: %+v", fallback)
	}
}
