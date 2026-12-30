package appstore

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	gohttp "net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/schollz/progressbar/v3"
	"howett.net/plist"
)

const testFlightPackageHost = "iosapps.itunes.apple.com"

var testFlightIdentityToken = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type TestFlightDownloadInput struct {
	Context                 context.Context
	Account                 Account
	AppID                   int64
	Version                 string
	DeviceID                string
	OutputPath              string
	Progress                *progressbar.ProgressBar
	DisableParallelDownload bool
}

type TestFlightDownloadOutput struct {
	DestinationPath string
	AppID           int64
	BundleID        string
	Version         string
	BuildVersion    string
	BuildID         int64
}

type testFlightInstallTicket struct {
	URL        string
	Sinfs      []Sinf
	Metadata   map[string]any
	DPInfo     []byte
	HardwareID []byte
}

type testFlightInstallResponse struct {
	Data testFlightInstallData `json:"data"`
}

type testFlightInstallData struct {
	URL            string              `json:"url"`
	Sinf           string              `json:"sinf"`
	DPInfo         string              `json:"dpInfo"`
	PackageSize    int64               `json:"packageSize"`
	ITunesMetadata map[string]any      `json:"iTunesMetadata"`
	Framework      testFlightFramework `json:"framework"`
	Packages       testFlightPackages  `json:"packages"`
}

type testFlightFramework struct {
	BundleID     string `json:"bundleId"`
	Version      string `json:"shortVersion"`
	BuildVersion string `json:"bundleVersion"`
}

type testFlightPackages struct {
	Full testFlightFullPackage `json:"full"`
}

type testFlightFullPackage struct {
	URL         string `json:"url"`
	Sinf        string `json:"sinf"`
	DPInfo      string `json:"dpInfo"`
	PackageSize int64  `json:"packageSizeBytes"`
}

type testFlightSinfEnvelope struct {
	Sinfs []Sinf `plist:"sinfs"`
}

func (t *appstore) TestFlightDownload(input TestFlightDownloadInput) (TestFlightDownloadOutput, error) {
	if input.AppID <= 0 {
		return TestFlightDownloadOutput{}, errors.New("TestFlight app ID must be positive")
	}

	ctx := input.Context
	if ctx == nil {
		ctx = context.Background()
	}

	session, err := t.loadTestFlightSession(input.Account.DirectoryServicesID)
	if err != nil {
		return TestFlightDownloadOutput{}, err
	}

	deviceID, err := resolveTestFlightDeviceID(input.DeviceID, session.DeviceID)
	if err != nil {
		return TestFlightDownloadOutput{}, fmt.Errorf("TestFlight --udid: %w", err)
	}

	hardwareID, err := testFlightHardwareID(deviceID)
	if err != nil {
		return TestFlightDownloadOutput{}, err
	}

	versions, err := t.testFlightListVersionsWithSession(ctx, input.Account, session, input.AppID)
	if err != nil {
		return TestFlightDownloadOutput{}, err
	}

	version, err := selectTestFlightVersion(versions, input.Version)
	if err != nil {
		return TestFlightDownloadOutput{}, err
	}

	build, err := t.resolveTestFlightBuild(ctx, input.Account, session, input.AppID, version)
	if err != nil {
		return TestFlightDownloadOutput{}, err
	}

	dsid, err := strconv.ParseUint(input.Account.DirectoryServicesID, 10, 64)
	if err != nil || dsid == 0 {
		return TestFlightDownloadOutput{}, errors.New("TestFlight requires a nonzero numeric account DSID")
	}

	// TestFlight uses a 20-byte device identity; never reuse or overwrite the App Store kbsync cache.
	kbsync, err := t.generateKBSync(ctx, hardwareID, dsid)
	if err != nil {
		return TestFlightDownloadOutput{}, fmt.Errorf("prepare TestFlight FairPlay request: %w", err)
	}

	payload := map[string]any{
		"kbSync":           kbsync,
		"udid":             deviceID,
		"deviceName":       "ipatool",
		"storefrontId":     strings.Split(input.Account.StoreFront, ",")[0],
		"isFromAutoUpdate": false,
	}
	path := testFlightAccountPath(session.AccountID) + "/apps/" + strconv.FormatInt(input.AppID, 10) +
		"/builds/" + strconv.FormatInt(build.ID, 10) + "/install"

	var response testFlightInstallResponse
	if err := t.testFlightSend(ctx, input.Account, session, gohttp.MethodPost, path, payload, &response); err != nil {
		return TestFlightDownloadOutput{}, err
	}

	ticket, identity, err := parseTestFlightInstallData(response.Data)
	if err != nil {
		return TestFlightDownloadOutput{}, err
	}

	ticket.HardwareID = hardwareID

	if identity.Version != version {
		return TestFlightDownloadOutput{}, fmt.Errorf("TestFlight returned version %q instead of %q", identity.Version, version)
	}

	if build.BundleID != "" && identity.BundleID != build.BundleID {
		return TestFlightDownloadOutput{}, errors.New("TestFlight returned a different app bundle")
	}

	destination, err := t.resolveDestinationPath(App{ID: input.AppID, BundleID: identity.BundleID}, identity.Version, input.OutputPath, PlatformIPhone)
	if err != nil {
		return TestFlightDownloadOutput{}, fmt.Errorf("failed to resolve destination path: %w", err)
	}

	if input.AppID > 0 {
		if ticket.Metadata == nil {
			ticket.Metadata = make(map[string]any)
		}

		if _, hasItemID := ticket.Metadata["itemId"]; !hasItemID {
			ticket.Metadata["itemId"] = uint64(input.AppID)
		}
	}

	if err := t.completeTestFlightDownload(ctx, input.Account, ticket, identity, destination, input.Progress, !input.DisableParallelDownload); err != nil {
		return TestFlightDownloadOutput{}, err
	}

	return TestFlightDownloadOutput{
		DestinationPath: destination,
		AppID:           input.AppID,
		BundleID:        identity.BundleID,
		Version:         identity.Version,
		BuildVersion:    identity.BuildVersion,
		BuildID:         build.ID,
	}, nil
}

func (t *appstore) completeTestFlightDownload(
	ctx context.Context,
	acc Account,
	ticket testFlightInstallTicket,
	identity testFlightFramework,
	destination string,
	progress *progressbar.ProgressBar,
	allowParallel bool,
) error {
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".ipatool-testflight-*")
	if err != nil {
		return fmt.Errorf("stage TestFlight package: %w", err)
	}
	defer os.RemoveAll(dir)

	encrypted := filepath.Join(dir, "encrypted")
	unwrapped := filepath.Join(dir, "unwrapped.ipa")
	prepared := filepath.Join(dir, "package.ipa")

	factory := t.macDecrypterFactory
	if factory == nil {
		factory = defaultMacPackageDecrypterFactory
	}

	var (
		decrypter macPackageDecrypter
		decErr    error
	)

	if t.authBackend != nil {
		decCtx, cancelDec := context.WithCancel(ctx)
		decCh := make(chan struct {
			decrypter macPackageDecrypter
			err       error
		}, 1)

		go func() {
			d, initErr := factory(decCtx, append([]byte(nil), ticket.HardwareID...), append([]byte(nil), ticket.DPInfo...))
			decCh <- struct {
				decrypter macPackageDecrypter
				err       error
			}{decrypter: d, err: initErr}
		}()

		if err := t.downloadFileWithOptions(ctx, ticket.URL, encrypted, progress, allowParallel); err != nil {
			cancelDec()

			res := <-decCh
			if res.decrypter != nil {
				_ = res.decrypter.Close()
			}

			return fmt.Errorf("failed to download TestFlight package: %w", err)
		}

		res := <-decCh
		cancelDec()

		decrypter, decErr = res.decrypter, res.err
	} else {
		if err := t.downloadFileWithOptions(ctx, ticket.URL, encrypted, progress, allowParallel); err != nil {
			return fmt.Errorf("failed to download TestFlight package: %w", err)
		}

		decrypter, decErr = factory(ctx, append([]byte(nil), ticket.HardwareID...), append([]byte(nil), ticket.DPInfo...))
	}

	if decErr != nil {
		return fmt.Errorf("failed to initialize TestFlight package decrypter: %w", decErr)
	}

	if err := t.decryptMacPackage(ctx, decrypter, encrypted, unwrapped); err != nil {
		return fmt.Errorf("unwrap TestFlight package: %w", err)
	}

	item := downloadItemResult{
		Metadata: ticket.Metadata,
		Sinfs:    ticket.Sinfs,
	}
	if err := t.applyPatchesWithSinfs(item, acc, unwrapped, prepared, nil, true); err != nil {
		return fmt.Errorf("patch TestFlight package: %w", err)
	}

	return publishTestFlightPackage(prepared, destination, identity)
}

func publishTestFlightPackage(source, output string, identity testFlightFramework) error {
	bundleID, version, err := readTestFlightAppInfo(source)
	if err != nil {
		return fmt.Errorf("validate TestFlight IPA: %w", err)
	}

	if bundleID != identity.BundleID || version != identity.Version {
		return errors.New("downloaded IPA does not match the selected TestFlight app and version")
	}

	if err := os.Chmod(source, 0o600); err != nil {
		return fmt.Errorf("protect TestFlight IPA: %w", err)
	}

	if err := os.Rename(source, output); err != nil {
		return fmt.Errorf("publish TestFlight IPA: %w", err)
	}

	return nil
}

func readTestFlightAppInfo(path string) (string, string, error) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return "", "", fmt.Errorf("open IPA: %w", err)
	}
	defer reader.Close()

	registerAppleZIPDecompressor(&reader.Reader)

	for _, file := range reader.File {
		if !isTopLevelAppInfoPlist(file.Name) {
			continue
		}

		rc, err := file.Open()
		if err != nil {
			return "", "", fmt.Errorf("open Info.plist: %w", err)
		}

		data, readErr := io.ReadAll(rc)
		closeErr := rc.Close()

		if readErr != nil {
			return "", "", fmt.Errorf("read Info.plist: %w", readErr)
		}

		if closeErr != nil {
			return "", "", fmt.Errorf("close Info.plist: %w", closeErr)
		}

		var info struct {
			BundleID string `plist:"CFBundleIdentifier"`
			Version  string `plist:"CFBundleShortVersionString"`
		}
		if _, err := plist.Unmarshal(data, &info); err != nil {
			return "", "", fmt.Errorf("decode Info.plist: %w", err)
		}

		return info.BundleID, info.Version, nil
	}

	return "", "", errors.New("missing top-level Info.plist in IPA")
}

func parseTestFlightInstallData(data testFlightInstallData) (testFlightInstallTicket, testFlightFramework, error) {
	packageURL := data.Packages.Full.URL
	if packageURL == "" {
		packageURL = data.URL
	}

	if err := validateTestFlightPackageURL(packageURL); err != nil {
		return testFlightInstallTicket{}, testFlightFramework{}, err
	}

	encodedSinfs := data.Packages.Full.Sinf
	if encodedSinfs == "" {
		encodedSinfs = data.Sinf
	}

	if encodedSinfs == "" {
		return testFlightInstallTicket{}, testFlightFramework{}, errors.New("TestFlight download contains no SINF")
	}

	var envelope testFlightSinfEnvelope
	if _, err := plist.Unmarshal([]byte(encodedSinfs), &envelope); err != nil {
		return testFlightInstallTicket{}, testFlightFramework{}, fmt.Errorf("decode TestFlight SINF: %w", err)
	}

	if len(envelope.Sinfs) == 0 {
		return testFlightInstallTicket{}, testFlightFramework{}, errors.New("TestFlight download contains no decoded SINF")
	}

	encodedDPInfo := data.Packages.Full.DPInfo
	if encodedDPInfo == "" {
		encodedDPInfo = data.DPInfo
	}

	dpInfo, err := base64.StdEncoding.Strict().DecodeString(encodedDPInfo)
	if err != nil {
		return testFlightInstallTicket{}, testFlightFramework{}, fmt.Errorf("decode TestFlight dpInfo: %w", err)
	}

	if len(dpInfo) != 88 {
		return testFlightInstallTicket{}, testFlightFramework{}, errors.New("TestFlight download contains invalid dpInfo")
	}

	if data.Framework.BundleID == "" || data.Framework.Version == "" || data.Framework.BuildVersion == "" ||
		!testFlightIdentityToken.MatchString(data.Framework.BundleID) ||
		!testFlightIdentityToken.MatchString(data.Framework.Version) ||
		!testFlightIdentityToken.MatchString(data.Framework.BuildVersion) {
		return testFlightInstallTicket{}, testFlightFramework{}, errors.New("TestFlight download has an invalid app identity")
	}

	metadata := data.ITunesMetadata
	if metadata == nil {
		metadata = make(map[string]any)
	}

	metadata["bundleShortVersionString"] = data.Framework.Version
	metadata["bundleVersion"] = data.Framework.BuildVersion
	metadata["bundleIdentifier"] = data.Framework.BundleID

	return testFlightInstallTicket{
		URL:      packageURL,
		Sinfs:    envelope.Sinfs,
		Metadata: metadata,
		DPInfo:   dpInfo,
	}, data.Framework, nil
}

func validateTestFlightPackageURL(raw string) error {
	parsed, err := url.ParseRequestURI(raw)
	if err != nil || parsed.Scheme != "https" || strings.ToLower(parsed.Hostname()) != testFlightPackageHost || parsed.Port() != "" ||
		parsed.User != nil || parsed.Path == "" || parsed.RawQuery == "" || parsed.Fragment != "" {
		return errors.New("TestFlight returned an invalid package URL")
	}

	return nil
}
