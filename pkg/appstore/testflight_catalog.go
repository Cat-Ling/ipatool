package appstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	gohttp "net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

type TestFlightApp struct {
	ID                     int64    `json:"appId"`
	Name                   string   `json:"name"`
	BundleID               string   `json:"bundleId,omitempty"`
	DeveloperName          string   `json:"developerName"`
	IconURL                string   `json:"iconUrl,omitempty"`
	Version                string   `json:"version,omitempty"`
	BuildVersion           string   `json:"buildVersion,omitempty"`
	BuildID                int64    `json:"buildId,omitempty"`
	ReleaseDate            string   `json:"releaseDate,omitempty"`
	Expiration             string   `json:"expiration,omitempty"`
	FileSizeBytes          int64    `json:"fileSizeBytes,omitempty"`
	WhatsNew               string   `json:"whatsNew,omitempty"`
	Description            string   `json:"description,omitempty"`
	CompatibilityStatement string   `json:"compatibilityStatement,omitempty"`
	SupportEmail           string   `json:"supportEmail,omitempty"`
	PrivacyPolicyURL       string   `json:"privacyPolicyUrl,omitempty"`
	ShareURL               string   `json:"shareUrl,omitempty"`
	SupportedDevices       []string `json:"supportedDevices,omitempty"`
	Platforms              []string `json:"platforms,omitempty"`
}

type TestFlightApps []TestFlightApp

func (apps TestFlightApps) MarshalZerologArray(a *zerolog.Array) {
	for _, app := range apps {
		a.Object(app)
	}
}

func (a TestFlightApp) MarshalZerologObject(event *zerolog.Event) {
	event.
		Int64("id", a.ID).
		Str("name", a.Name).
		Str("developerName", a.DeveloperName)
	if a.BundleID != "" {
		event.Str("bundleId", a.BundleID)
	}
	if a.IconURL != "" {
		event.Str("iconUrl", a.IconURL)
	}
	if a.Version != "" {
		event.Str("version", a.Version)
	}
	if a.BuildVersion != "" {
		event.Str("buildVersion", a.BuildVersion)
	}
	if a.BuildID > 0 {
		event.Int64("buildId", a.BuildID)
	}
	if a.ReleaseDate != "" {
		event.Str("releaseDate", a.ReleaseDate)
	}
	if a.Expiration != "" {
		event.Str("expiration", a.Expiration)
	}
	if a.FileSizeBytes > 0 {
		event.Int64("fileSizeBytes", a.FileSizeBytes)
	}
	if a.WhatsNew != "" {
		event.Str("whatsNew", a.WhatsNew)
	}
	if a.Description != "" {
		event.Str("description", a.Description)
	}
	if a.CompatibilityStatement != "" {
		event.Str("compatibilityStatement", a.CompatibilityStatement)
	}
	if a.SupportEmail != "" {
		event.Str("supportEmail", a.SupportEmail)
	}
	if a.PrivacyPolicyURL != "" {
		event.Str("privacyPolicyUrl", a.PrivacyPolicyURL)
	}
	if a.ShareURL != "" {
		event.Str("shareUrl", a.ShareURL)
	}
	if len(a.SupportedDevices) > 0 {
		event.Strs("supportedDevices", a.SupportedDevices)
	}
	if len(a.Platforms) > 0 {
		event.Strs("platforms", a.Platforms)
	}
}

type TestFlightVersion struct {
	Name string `json:"trainVersion"`
}

type TestFlightListAppsInput struct {
	Context context.Context
	Account Account
}

type TestFlightListAppsOutput struct {
	Apps []TestFlightApp
}

type TestFlightListVersionsInput struct {
	Context context.Context
	Account Account
	AppID   int64
}

type TestFlightListVersionsOutput struct {
	Versions []TestFlightVersion
}

type testFlightBuild struct {
	ID         int64  `json:"id"`
	BundleID   string `json:"bundleId"`
	Version    string `json:"cfBundleShortVersion"`
	UploadDate string `json:"uploadDate"`
	Latest     bool   `json:"latestAvailableBuild"`
}

func (t *appstore) TestFlightListApps(input TestFlightListAppsInput) (TestFlightListAppsOutput, error) {
	session, err := t.loadTestFlightSession(input.Account.DirectoryServicesID)
	if err != nil {
		return TestFlightListAppsOutput{}, err
	}

	apps, err := t.testFlightListAppsWithSession(input.Context, input.Account, session)
	if err != nil {
		return TestFlightListAppsOutput{}, err
	}

	return TestFlightListAppsOutput{Apps: apps}, nil
}

func (t *appstore) testFlightListAppsWithSession(ctx context.Context, acc Account, session TestFlightSession) ([]TestFlightApp, error) {
	// Prefer the single bulk v3 endpoint so we get full TestFlight metadata (icons,
	// build info, release notes, descriptions, devices) in one request without extra API calls.
	v3Path := "/v3/accounts/" + url.PathEscape(session.AccountID) + "/apps?allDetailsCount=10000"
	var rawV3 json.RawMessage
	if err := t.testFlightSend(ctx, acc, session, gohttp.MethodGet, v3Path, nil, &rawV3); err == nil {
		if apps := parseTestFlightAppsPayload(rawV3); len(apps) > 0 {
			sortTestFlightApps(apps)
			return apps, nil
		}
	} else if errors.Is(err, ErrTestFlightSessionExpired) {
		return nil, err
	}

	v4Path := "/v4/accounts/" + url.PathEscape(session.AccountID) + "/apps?allDetailsCount=10000"
	var rawV4 json.RawMessage
	err := t.testFlightSend(ctx, acc, session, gohttp.MethodGet, v4Path, nil, &rawV4)
	if err != nil {
		if errors.Is(err, ErrTestFlightSessionExpired) {
			return nil, err
		}
		// Fallback to plain v4 without query parameters if the server rejects allDetailsCount.
		plainV4Path := "/v4/accounts/" + url.PathEscape(session.AccountID) + "/apps"
		if plainErr := t.testFlightSend(ctx, acc, session, gohttp.MethodGet, plainV4Path, nil, &rawV4); plainErr != nil {
			return nil, plainErr
		}
	}

	apps := parseTestFlightAppsPayload(rawV4)
	sortTestFlightApps(apps)
	return apps, nil
}

func sortTestFlightApps(apps []TestFlightApp) {
	slices.SortFunc(apps, func(a, b TestFlightApp) int {
		return cmp.Or(cmp.Compare(a.DeveloperName, b.DeveloperName), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
}

func parseTestFlightAppsPayload(raw []byte) []TestFlightApp {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil
	}

	var items []any
	switch data := root["data"].(type) {
	case []any:
		items = data
	case map[string]any:
		if nested, ok := data["apps"].([]any); ok {
			items = nested
		}
	}
	if len(items) == 0 {
		if top, ok := root["apps"].([]any); ok {
			items = top
		}
	}

	apps := make([]TestFlightApp, 0, len(items))
	for _, entry := range items {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		app, ok := parseTestFlightAppDetail(m)
		if ok {
			apps = append(apps, app)
		}
	}
	return apps
}

func parseTestFlightAppDetail(payload map[string]any) (TestFlightApp, bool) {
	id := tfFirstInt64(payload, "appId", "appAdamId", "adamId", "id")
	if id <= 0 {
		return TestFlightApp{}, false
	}

	app := TestFlightApp{
		ID:               id,
		Name:             tfFirstString(payload, "name", "appName", "bundleName"),
		BundleID:         tfFirstString(payload, "bundleId", "bundleID"),
		DeveloperName:    tfFirstString(payload, "developerName", "providerName"),
		ShareURL:         tfFirstString(payload, "shareUrl", "publicUrl"),
		PrivacyPolicyURL: tfFirstString(payload, "privacyPolicyUrl"),
		SupportEmail:     tfFirstString(payload, "supportEmail", "feedbackEmail"),
	}

	// Pick the best platform build (prefer iOS).
	var chosenBuild map[string]any
	if rawPlatforms, ok := payload["platforms"].([]any); ok {
		for _, pEntry := range rawPlatforms {
			pm, ok := pEntry.(map[string]any)
			if !ok {
				continue
			}
			pname := strings.ToLower(tfFirstString(pm, "name"))
			if pname != "" {
				app.Platforms = appendUniqueString(app.Platforms, pname)
			}
			bm, ok := pm["build"].(map[string]any)
			if !ok {
				continue
			}
			if chosenBuild == nil || pname == "ios" {
				chosenBuild = bm
			}
		}
	}

	if chosenBuild != nil {
		if app.BundleID == "" {
			app.BundleID = tfFirstString(chosenBuild, "bundleId", "bundleID")
		}
		if app.Name == "" {
			app.Name = tfFirstString(chosenBuild, "name")
		}
		if app.DeveloperName == "" {
			app.DeveloperName = tfFirstString(chosenBuild, "providerName", "developerName")
		}
		app.BuildID = tfFirstInt64(chosenBuild, "id")
		app.Version = tfFirstString(chosenBuild, "cfBundleShortVersion", "shortVersion")
		app.BuildVersion = tfFirstString(chosenBuild, "cfBundleVersion", "version")
		app.ReleaseDate = tfFirstString(chosenBuild, "releaseDate", "lastModified", "uploadDate")
		app.Expiration = tfFirstString(chosenBuild, "expiration", "expirationDate")
		app.FileSizeBytes = tfFirstInt64(chosenBuild, "fileSize", "fileSizeUncompressed")
		app.Description = tfFirstString(chosenBuild, "description")
		app.CompatibilityStatement = tfFirstString(chosenBuild, "compatibilityMessage", "compatibilityStatement")
		if app.SupportEmail == "" {
			app.SupportEmail = tfFirstString(chosenBuild, "supportEmail", "feedbackEmail")
		}
		if app.PrivacyPolicyURL == "" {
			app.PrivacyPolicyURL = tfFirstString(chosenBuild, "privacyPolicyUrl")
		}
		if app.ShareURL == "" {
			app.ShareURL = tfFirstString(chosenBuild, "shareUrl", "publicUrl")
		}

		if fw, ok := chosenBuild["framework"].(map[string]any); ok {
			if notes := tfLocalizedValue(fw["testNotes"]); notes != "" {
				app.WhatsNew = notes
			}
			if app.Name == "" {
				app.Name = tfLocalizedValue(fw["displayName"])
			}
		}
		if app.WhatsNew == "" {
			app.WhatsNew = tfFirstString(chosenBuild, "whatsNew")
		}

		if fams, ok := chosenBuild["deviceFamilyInfo"].([]any); ok {
			for _, f := range fams {
				if fm, ok := f.(map[string]any); ok {
					if name := tfFirstString(fm, "name"); name != "" {
						app.SupportedDevices = appendUniqueString(app.SupportedDevices, name)
					}
				}
			}
		}

		app.IconURL = tfPickIconURL(chosenBuild)
	}

	if app.IconURL == "" {
		app.IconURL = tfPickIconURL(payload)
	}

	if app.Version == "" {
		if rawVersions, ok := payload["versions"].([]any); ok && len(rawVersions) > 0 {
			if vm, ok := rawVersions[0].(map[string]any); ok {
				app.Version = tfFirstString(vm, "version", "shortVersion", "versionString")
			}
		}
	}

	return app, true
}

func tfPickIconURL(m map[string]any) string {
	if rawSet, ok := m["iconSet"].([]any); ok {
		var fallback string
		for _, item := range rawSet {
			im, ok := item.(map[string]any)
			if !ok {
				continue
			}
			asset, ok := im["iconAsset"].(map[string]any)
			if !ok {
				continue
			}
			tmpl := tfFirstString(asset, "URLTemplate", "urlTemplate")
			if tmpl == "" || !strings.Contains(tmpl, "http") {
				continue
			}
			resolved := resolveTestFlightIconTemplate(tmpl, 512)
			if strings.EqualFold(tfFirstString(im, "iconType"), "largeApp") {
				return resolved
			}
			if fallback == "" {
				fallback = resolved
			}
		}
		if fallback != "" {
			return fallback
		}
	}

	if asset, ok := m["iconAsset"].(map[string]any); ok {
		if tmpl := tfFirstString(asset, "URLTemplate", "urlTemplate"); strings.Contains(tmpl, "http") {
			return resolveTestFlightIconTemplate(tmpl, 512)
		}
	}

	if direct := tfFirstString(m, "iconUrl", "iconURL", "artworkUrl512", "artworkUrl100"); strings.Contains(direct, "http") {
		return direct
	}
	return ""
}

func resolveTestFlightIconTemplate(tmpl string, size int) string {
	s := strconv.Itoa(size)
	r := strings.NewReplacer("{w}", s, "{h}", s, "{c}", "bb", "{f}", "png")
	out := r.Replace(tmpl)
	if strings.ContainsAny(out, "{}") {
		return ""
	}
	return out
}

func tfLocalizedValue(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		for _, key := range []string{"en-US", "en", "en_US"} {
			if s, ok := v[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		for _, val := range v {
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func tfFirstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := m[key].(string); ok {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func tfFirstInt64(m map[string]any, keys ...string) int64 {
	for _, key := range keys {
		switch v := m[key].(type) {
		case float64:
			if v > 0 {
				return int64(v)
			}
		case int64:
			if v > 0 {
				return v
			}
		case json.Number:
			if n, err := v.Int64(); err == nil && n > 0 {
				return n
			}
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func appendUniqueString(slice []string, value string) []string {
	for _, existing := range slice {
		if strings.EqualFold(existing, value) {
			return slice
		}
	}
	return append(slice, value)
}

func (t *appstore) TestFlightListVersions(input TestFlightListVersionsInput) (TestFlightListVersionsOutput, error) {
	if input.AppID <= 0 {
		return TestFlightListVersionsOutput{}, errors.New("TestFlight app ID must be positive")
	}

	session, err := t.loadTestFlightSession(input.Account.DirectoryServicesID)
	if err != nil {
		return TestFlightListVersionsOutput{}, err
	}

	versions, err := t.testFlightListVersionsWithSession(input.Context, input.Account, session, input.AppID)
	if err != nil {
		return TestFlightListVersionsOutput{}, err
	}

	return TestFlightListVersionsOutput{Versions: versions}, nil
}

func (t *appstore) testFlightListVersionsWithSession(ctx context.Context, acc Account, session TestFlightSession, appID int64) ([]TestFlightVersion, error) {
	path := testFlightAccountPath(session.AccountID) + "/apps/" + strconv.FormatInt(appID, 10) + "/platforms/ios/trains"

	var response struct {
		Data []TestFlightVersion `json:"data"`
	}
	if err := t.testFlightSend(ctx, acc, session, gohttp.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}

	versions := make([]TestFlightVersion, 0, len(response.Data))
	seen := make(map[string]bool, len(response.Data))

	for _, version := range response.Data {
		version.Name = strings.TrimSpace(version.Name)
		if version.Name == "" || seen[version.Name] {
			continue
		}

		seen[version.Name] = true
		versions = append(versions, version)
	}

	return versions, nil
}

func (t *appstore) resolveTestFlightBuild(ctx context.Context, acc Account, session TestFlightSession, appID int64, version string) (testFlightBuild, error) {
	if appID <= 0 || strings.TrimSpace(version) == "" {
		return testFlightBuild{}, errors.New("TestFlight app ID and version are required")
	}

	path := testFlightAccountPath(session.AccountID) + "/apps/" + strconv.FormatInt(appID, 10) +
		"/platforms/ios/trains/" + url.PathEscape(version) + "/builds"

	var response struct {
		Data []testFlightBuild `json:"data"`
	}
	if err := t.testFlightSend(ctx, acc, session, gohttp.MethodGet, path, nil, &response); err != nil {
		return testFlightBuild{}, err
	}

	selected := newestTestFlightBuild(response.Data, version)
	if selected.ID == 0 {
		return testFlightBuild{}, fmt.Errorf("no active TestFlight build is available for version %s", version)
	}

	return selected, nil
}

func newestTestFlightBuild(builds []testFlightBuild, version string) testFlightBuild {
	var (
		best     testFlightBuild
		bestDate time.Time
	)

	for _, candidate := range builds {
		if candidate.ID <= 0 || (candidate.Version != "" && candidate.Version != version) ||
			(candidate.BundleID != "" && !testFlightIdentityToken.MatchString(candidate.BundleID)) {
			continue
		}

		date, _ := time.Parse(time.RFC3339, candidate.UploadDate)
		if best.ID == 0 || (candidate.Latest && !best.Latest) ||
			(candidate.Latest == best.Latest && (date.After(bestDate) || (date.Equal(bestDate) && candidate.ID > best.ID))) {
			best, bestDate = candidate, date
		}
	}

	return best
}

func selectTestFlightVersion(versions []TestFlightVersion, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		if len(versions) == 0 {
			return "", errors.New("no TestFlight versions are available")
		}

		return versions[0].Name, nil
	}

	for _, version := range versions {
		if version.Name == requested {
			return requested, nil
		}
	}

	return "", fmt.Errorf("TestFlight version %q is not available", requested)
}
