package appstore

import (
	"cmp"
	"context"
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
	ID            int64  `json:"appId"`
	Name          string `json:"name"`
	DeveloperName string `json:"developerName"`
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
	path := "/v4/accounts/" + url.PathEscape(session.AccountID) + "/apps"

	var response struct {
		Data struct {
			Apps []TestFlightApp `json:"apps"`
		} `json:"data"`
	}
	if err := t.testFlightSend(ctx, acc, session, gohttp.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}

	apps := response.Data.Apps
	slices.SortFunc(apps, func(a, b TestFlightApp) int {
		return cmp.Or(cmp.Compare(a.DeveloperName, b.DeveloperName), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})

	return apps, nil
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
