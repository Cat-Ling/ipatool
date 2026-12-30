package cmd

import (
	"context"
	"errors"

	"github.com/majd/ipatool/v2/pkg/appstore"
	"github.com/majd/ipatool/v2/pkg/log"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakeTestFlightAppStore struct {
	appstore.AppStore
	account          appstore.Account
	accountInfoErr   error
	loginCalls       int
	loginInput       appstore.TestFlightLoginInput
	loginErr         error
	loginOut         appstore.TestFlightLoginOutput
	sessionOut       appstore.TestFlightSessionInfoOutput
	sessionErr       error
	revokeCalls      int
	revokeErr        error
	appsCalls        int
	appsErrs         []error
	appsOut          appstore.TestFlightListAppsOutput
	versionsCalls    int
	versionsInput    appstore.TestFlightListVersionsInput
	versionsOut      appstore.TestFlightListVersionsOutput
	versionsErr      error
	resolveLinkInput appstore.TestFlightPublicLinkInput
	resolveLinkOut   appstore.TestFlightPublicLinkOutput
	resolveLinkErr   error
	acceptLinkCalls  int
	acceptLinkInput  appstore.TestFlightPublicLinkInput
	acceptLinkErr    error
	downloadCalls    int
	downloadInput    appstore.TestFlightDownloadInput
	downloadErrs     []error
	downloadOut      appstore.TestFlightDownloadOutput
}

func (f *fakeTestFlightAppStore) AccountInfo() (appstore.AccountInfoOutput, error) {
	if f.accountInfoErr != nil {
		return appstore.AccountInfoOutput{}, f.accountInfoErr
	}

	return appstore.AccountInfoOutput{Account: f.account}, nil
}

func (f *fakeTestFlightAppStore) TestFlightLogin(input appstore.TestFlightLoginInput) (appstore.TestFlightLoginOutput, error) {
	f.loginCalls++
	f.loginInput = input

	if f.loginErr != nil {
		return appstore.TestFlightLoginOutput{}, f.loginErr
	}

	return f.loginOut, nil
}

func (f *fakeTestFlightAppStore) TestFlightSessionInfo(appstore.TestFlightSessionInfoInput) (appstore.TestFlightSessionInfoOutput, error) {
	return f.sessionOut, f.sessionErr
}

func (f *fakeTestFlightAppStore) TestFlightRevoke() error {
	f.revokeCalls++

	return f.revokeErr
}

func (f *fakeTestFlightAppStore) TestFlightListApps(appstore.TestFlightListAppsInput) (appstore.TestFlightListAppsOutput, error) {
	f.appsCalls++
	if len(f.appsErrs) >= f.appsCalls && f.appsErrs[f.appsCalls-1] != nil {
		return appstore.TestFlightListAppsOutput{}, f.appsErrs[f.appsCalls-1]
	}

	return f.appsOut, nil
}

func (f *fakeTestFlightAppStore) TestFlightListVersions(input appstore.TestFlightListVersionsInput) (appstore.TestFlightListVersionsOutput, error) {
	f.versionsCalls++
	f.versionsInput = input

	return f.versionsOut, f.versionsErr
}

func (f *fakeTestFlightAppStore) TestFlightResolvePublicLink(input appstore.TestFlightPublicLinkInput) (appstore.TestFlightPublicLinkOutput, error) {
	f.resolveLinkInput = input

	return f.resolveLinkOut, f.resolveLinkErr
}

func (f *fakeTestFlightAppStore) TestFlightAcceptPublicLink(input appstore.TestFlightPublicLinkInput) error {
	f.acceptLinkCalls++
	f.acceptLinkInput = input

	return f.acceptLinkErr
}

func (f *fakeTestFlightAppStore) TestFlightDownload(input appstore.TestFlightDownloadInput) (appstore.TestFlightDownloadOutput, error) {
	f.downloadCalls++
	f.downloadInput = input

	if len(f.downloadErrs) >= f.downloadCalls && f.downloadErrs[f.downloadCalls-1] != nil {
		return appstore.TestFlightDownloadOutput{}, f.downloadErrs[f.downloadCalls-1]
	}

	return f.downloadOut, nil
}

var _ = Describe("TestFlight command", func() {
	var store *fakeTestFlightAppStore

	BeforeEach(func() {
		previousDependencies := dependencies
		DeferCleanup(func() { dependencies = previousDependencies })
		store = &fakeTestFlightAppStore{
			account: appstore.Account{
				Email:               "tester@example.com",
				Password:            "secret",
				DirectoryServicesID: "12345",
				StoreFront:          "143441-1,29",
			},
			loginOut: appstore.TestFlightLoginOutput{
				Session: appstore.TestFlightSession{AccountID: "acct-1", DeviceID: "0000"},
			},
			sessionOut: appstore.TestFlightSessionInfoOutput{
				Session: appstore.TestFlightSession{AccountID: "acct-1", DeviceID: "0000"},
			},
		}
		dependencies.AppStore = store
		dependencies.Logger = log.NewLogger(log.Args{})
	})

	run := func(interactive bool, args ...string) error {
		cmd := testflightCmd()
		cmd.SetContext(context.WithValue(context.Background(), interactiveKey, interactive))
		cmd.SetArgs(args)

		return cmd.Execute()
	}

	It("registers testflight under rootCmd", func() {
		found, _, err := rootCmd().Find([]string{"testflight"})
		Expect(err).NotTo(HaveOccurred())
		Expect(found.Name()).To(Equal("testflight"))
	})

	It("logs in non-interactively and exits cleanly when 2FA is required", func() {
		store.loginErr = appstore.ErrAuthCodeRequired
		Expect(run(false, "auth", "login")).To(Succeed())
		Expect(store.loginCalls).To(Equal(1))
		Expect(store.loginInput.TriggerAuthCode).To(BeTrue())
		Expect(store.loginInput.Verify).To(BeNil())
	})

	It("passes --auth-code and --udid during auth login", func() {
		Expect(run(false, "auth", "login", "--auth-code", "123456", "--udid", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")).To(Succeed())
		Expect(store.loginInput.AuthCode).To(Equal("123456"))
		Expect(store.loginInput.DeviceID).To(Equal("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
		Expect(store.loginInput.TriggerAuthCode).To(BeFalse())
	})

	It("reports session info and revokes credentials", func() {
		Expect(run(false, "auth", "info")).To(Succeed())
		Expect(run(false, "auth", "revoke")).To(Succeed())
		Expect(store.revokeCalls).To(Equal(1))
	})

	It("auto-authenticates once without triggering 2FA push and retries apps when session expired", func() {
		store.appsErrs = []error{appstore.ErrTestFlightSessionExpired, nil}
		store.appsOut = appstore.TestFlightListAppsOutput{
			Apps: []appstore.TestFlightApp{{ID: 100, Name: "Beta", DeveloperName: "Dev"}},
		}

		Expect(run(false, "apps")).To(Succeed())
		Expect(store.loginCalls).To(Equal(1))
		Expect(store.loginInput.TriggerAuthCode).To(BeFalse())
		Expect(store.appsCalls).To(Equal(2))
	})

	It("lists versions using either -i or positional argument", func() {
		store.versionsOut = appstore.TestFlightListVersionsOutput{
			Versions: []appstore.TestFlightVersion{{Name: "2.0.0"}},
		}

		Expect(run(false, "list-versions", "-i", "100")).To(Succeed())
		Expect(store.versionsInput.AppID).To(Equal(int64(100)))

		Expect(run(false, "list-versions", "200")).To(Succeed())
		Expect(store.versionsInput.AppID).To(Equal(int64(200)))

		Expect(run(false, "list-versions", "not-a-number")).To(MatchError(ContainSubstring("invalid TestFlight app ID")))
		Expect(run(false, "list-versions")).To(MatchError(ContainSubstring("required")))
	})

	It("previews and accepts public links", func() {
		store.resolveLinkOut = appstore.TestFlightPublicLinkOutput{
			Link: appstore.TestFlightPublicLink{
				Status: appstore.TestFlightPublicLinkOpen,
				App:    appstore.TestFlightPublicLinkApp{ID: 100, Name: "Beta", ProviderName: "Dev"},
			},
		}

		Expect(run(false, "link", "https://testflight.apple.com/join/CODE123")).To(Succeed())
		Expect(store.acceptLinkCalls).To(BeZero())

		Expect(run(false, "link", "CODE123", "--accept")).To(Succeed())
		Expect(store.acceptLinkCalls).To(Equal(1))
		Expect(store.acceptLinkInput.Link).To(Equal("CODE123"))
	})

	It("rejects accepting an unavailable public link", func() {
		store.resolveLinkOut = appstore.TestFlightPublicLinkOutput{
			Link: appstore.TestFlightPublicLink{
				Status: appstore.TestFlightPublicLinkFull,
				App:    appstore.TestFlightPublicLinkApp{ID: 100, Name: "Beta", ProviderName: "Dev"},
			},
		}

		Expect(run(false, "link", "CODE123", "--accept")).To(MatchError("this TestFlight beta is full"))
		Expect(store.acceptLinkCalls).To(BeZero())
	})

	It("downloads a TestFlight app and retries after session expiry", func() {
		store.downloadErrs = []error{appstore.ErrTestFlightSessionExpired, nil}
		store.downloadOut = appstore.TestFlightDownloadOutput{
			DestinationPath: "beta.ipa",
			AppID:           100,
			BundleID:        "com.example.beta",
			Version:         "2.0.0",
			BuildVersion:    "42",
			BuildID:         9,
		}

		Expect(run(false, "download", "100", "--version", "2.0.0", "-o", "beta.ipa", "--no-parallel")).To(Succeed())
		Expect(store.loginCalls).To(Equal(1))
		Expect(store.downloadCalls).To(Equal(2))
		Expect(store.downloadInput.AppID).To(Equal(int64(100)))
		Expect(store.downloadInput.Version).To(Equal("2.0.0"))
		Expect(store.downloadInput.OutputPath).To(Equal("beta.ipa"))
		Expect(store.downloadInput.DisableParallelDownload).To(BeTrue())
	})

	It("reports a clear error when auto-auth requires 2FA non-interactively", func() {
		store.appsErrs = []error{appstore.ErrTestFlightSessionExpired, appstore.ErrTestFlightSessionExpired}
		store.loginErr = errors.New("wrapped")
		Expect(run(false, "apps")).To(MatchError("wrapped"))

		store.loginErr = appstore.ErrAuthCodeRequired
		Expect(run(false, "apps")).To(MatchError("TestFlight authentication requires 2FA; run 'ipatool testflight auth login' or pass '--auth-code'"))
	})
})
