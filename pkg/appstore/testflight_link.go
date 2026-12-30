package appstore

import (
	"context"
	"errors"
	"fmt"
	gohttp "net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const (
	TestFlightPublicLinkOpen       = "OPEN"
	TestFlightPublicLinkFull       = "FULL"
	TestFlightPublicLinkDisabled   = "DISABLED"
	TestFlightPublicLinkNoBuilds   = "NO_BUILDS"
	TestFlightPublicLinkWithdrawn  = "WITHDRAWN"
	TestFlightPublicLinkMissingApp = "MISSING_APP"
	TestFlightPublicLinkInvalid    = "INVALID"
)

var testFlightPublicLinkCode = regexp.MustCompile(`^[A-Za-z0-9]{1,128}$`)

type TestFlightPublicLink struct {
	App    TestFlightPublicLinkApp `json:"app"`
	Status string                  `json:"status"`
}

type TestFlightPublicLinkApp struct {
	ID           int64                          `json:"appAdamId"`
	Name         string                         `json:"name"`
	BundleID     string                         `json:"bundleId,omitempty"`
	Platforms    []TestFlightPublicLinkPlatform `json:"platforms"`
	ProviderName string                         `json:"providerName"`
	ShareURL     string                         `json:"shareUrl,omitempty"`
}

type TestFlightPublicLinkPlatform struct {
	Name  string                    `json:"name,omitempty"`
	Build TestFlightPublicLinkBuild `json:"build"`
}

type TestFlightPublicLinkBuild struct {
	BundleID             string `json:"bundleId,omitempty"`
	Version              string `json:"cfBundleShortVersion,omitempty"`
	BuildVersion         string `json:"cfBundleVersion,omitempty"`
	Description          string `json:"description,omitempty"`
	WhatsNew             string `json:"whatsNew,omitempty"`
	Expiration           string `json:"expiration,omitempty"`
	FileSizeBytes        int64  `json:"fileSize,omitempty"`
	CompatibilityMessage string `json:"compatibilityMessage"`
	Compatible           bool   `json:"compatible"`
	ProviderName         string `json:"providerName"`
}

type TestFlightPublicLinkInput struct {
	Context context.Context
	Account Account
	Link    string
}

type TestFlightPublicLinkOutput struct {
	Link TestFlightPublicLink
}

func ParseTestFlightPublicLink(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if testFlightPublicLinkCode.MatchString(raw) {
		return raw, nil
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Port() != "" || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Scheme != "https" && parsed.Scheme != "itms-beta") ||
		!strings.EqualFold(parsed.Hostname(), "testflight.apple.com") {
		return "", errors.New("invalid TestFlight public link or code")
	}

	parts := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
	if len(parts) != 2 || parts[0] != "join" {
		return "", errors.New("invalid TestFlight public link or code")
	}

	code, err := url.PathUnescape(parts[1])
	if err != nil || !testFlightPublicLinkCode.MatchString(code) {
		return "", errors.New("invalid TestFlight public link or code")
	}

	return code, nil
}

func (t *appstore) TestFlightResolvePublicLink(input TestFlightPublicLinkInput) (TestFlightPublicLinkOutput, error) {
	code, err := ParseTestFlightPublicLink(input.Link)
	if err != nil {
		return TestFlightPublicLinkOutput{}, err
	}

	session, err := t.loadTestFlightSession(input.Account.DirectoryServicesID)
	if err != nil {
		return TestFlightPublicLinkOutput{}, err
	}

	var response struct {
		Data TestFlightPublicLink `json:"data"`
	}
	if err := t.testFlightSend(input.Context, input.Account, session, gohttp.MethodGet, testFlightPublicLinkPath(session.AccountID, code), nil, &response); err != nil {
		return TestFlightPublicLinkOutput{}, err
	}

	link, err := normalizeTestFlightPublicLink(response.Data)
	if err != nil {
		return TestFlightPublicLinkOutput{}, err
	}

	return TestFlightPublicLinkOutput{Link: link}, nil
}

func (t *appstore) TestFlightAcceptPublicLink(input TestFlightPublicLinkInput) error {
	code, err := ParseTestFlightPublicLink(input.Link)
	if err != nil {
		return err
	}

	session, err := t.loadTestFlightSession(input.Account.DirectoryServicesID)
	if err != nil {
		return err
	}

	payload := map[string]string{"userAction": "ACCEPTED"}

	return t.testFlightSend(input.Context, input.Account, session, gohttp.MethodPut, testFlightPublicLinkPath(session.AccountID, code), payload, nil)
}

func testFlightPublicLinkPath(accountID, code string) string {
	return "/v3/accounts/" + url.PathEscape(accountID) + "/ru/" + url.PathEscape(code)
}

func knownTestFlightPublicLinkStatus(status string) bool {
	switch status {
	case TestFlightPublicLinkOpen, TestFlightPublicLinkFull, TestFlightPublicLinkDisabled, TestFlightPublicLinkNoBuilds,
		TestFlightPublicLinkWithdrawn, TestFlightPublicLinkMissingApp, TestFlightPublicLinkInvalid:
		return true
	default:
		return false
	}
}

func normalizeTestFlightPublicLink(link TestFlightPublicLink) (TestFlightPublicLink, error) {
	if link.App.ProviderName == "" {
		for _, platform := range link.App.Platforms {
			if platform.Build.ProviderName != "" {
				link.App.ProviderName = platform.Build.ProviderName

				break
			}
		}
	}

	if link.App.ID <= 0 || !safeTestFlightDisplayText(link.App.Name) ||
		!safeTestFlightDisplayText(link.App.ProviderName) || !knownTestFlightPublicLinkStatus(link.Status) {
		return TestFlightPublicLink{}, errors.New("TestFlight returned an invalid public link preview")
	}

	return link, nil
}

func safeTestFlightDisplayText(value string) bool {
	if value == "" || len(value) > 512 {
		return false
	}

	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}

	return true
}

func (l TestFlightPublicLink) AvailabilityError() error {
	switch l.Status {
	case TestFlightPublicLinkOpen:
		return nil
	case TestFlightPublicLinkFull:
		return errors.New("this TestFlight beta is full")
	case TestFlightPublicLinkDisabled:
		return errors.New("this TestFlight beta is not accepting new testers")
	case TestFlightPublicLinkNoBuilds:
		return errors.New("this TestFlight beta has no available builds")
	case TestFlightPublicLinkWithdrawn, TestFlightPublicLinkMissingApp:
		return errors.New("this TestFlight beta is no longer available")
	case TestFlightPublicLinkInvalid:
		return errors.New("this TestFlight public link is invalid")
	default:
		return fmt.Errorf("unknown TestFlight public link status %q", l.Status)
	}
}

func (l TestFlightPublicLink) CompatibilityWarning() string {
	if len(l.App.Platforms) == 0 {
		return ""
	}

	for _, platform := range l.App.Platforms {
		if platform.Build.Compatible {
			return ""
		}
	}

	for _, platform := range l.App.Platforms {
		if safeTestFlightDisplayText(platform.Build.CompatibilityMessage) {
			return platform.Build.CompatibilityMessage
		}
	}

	return "no compatible build is available for this TestFlight device"
}
