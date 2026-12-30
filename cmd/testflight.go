package cmd

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/majd/ipatool/v2/internal/storeauth"
	"github.com/majd/ipatool/v2/pkg/appstore"
	"github.com/spf13/cobra"
)

type testFlightOptions struct {
	udid     string
	authCode string
}

//nolint:wrapcheck
func testflightCmd() *cobra.Command {
	var opts testFlightOptions

	cmd := &cobra.Command{
		Use:   "testflight",
		Short: "Browse, join, and download TestFlight beta apps",
	}

	cmd.PersistentFlags().StringVar(&opts.udid, "udid", "", "override the TestFlight download identity (40 hexadecimal digits)")
	cmd.PersistentFlags().StringVar(&opts.authCode, "auth-code", "", "2FA code for TestFlight authentication")

	cmd.AddCommand(testflightAuthCmd(&opts))
	cmd.AddCommand(testflightAppsCmd(&opts))
	cmd.AddCommand(testflightListVersionsCmd(&opts))
	cmd.AddCommand(testflightLinkCmd(&opts))
	cmd.AddCommand(testflightDownloadCmd(&opts))

	return cmd
}

func testflightAuthCmd(opts *testFlightOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Authenticate with TestFlight using your App Store account",
	}

	cmd.AddCommand(testflightAuthLoginCmd(opts))
	cmd.AddCommand(testflightAuthInfoCmd())
	cmd.AddCommand(testflightAuthRevokeCmd())

	return cmd
}

//nolint:wrapcheck
func testflightAuthLoginCmd(opts *testFlightOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "login",
		Short: "Login to TestFlight with your active App Store account",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info, err := dependencies.AppStore.AccountInfo()
			if err != nil {
				return err
			}

			acc := info.Account
			interactive, _ := cmd.Context().Value(interactiveKey).(bool)

			loginOut, err := loginTestFlightWithRefresh(cmd.Context(), dependencies.AppStore, &acc, opts, interactive, !interactive && opts.authCode == "")
			if errors.Is(err, appstore.ErrAuthCodeRequired) && !interactive {
				dependencies.Logger.Log().Msg("2FA code is required; run the command again and supply a code using the `--auth-code` flag")

				return nil
			}

			if err != nil {
				return err
			}

			dependencies.Logger.Log().
				Str("accountID", loginOut.Session.AccountID).
				Str("deviceID", loginOut.Session.DeviceID).
				Str("email", acc.Email).
				Bool("success", true).
				Send()

			return nil
		},
	}
}

//nolint:wrapcheck
func testflightAuthInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show current TestFlight session info",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			info, err := dependencies.AppStore.AccountInfo()
			if err != nil {
				return err
			}

			out, err := dependencies.AppStore.TestFlightSessionInfo(appstore.TestFlightSessionInfoInput{
				Account: info.Account,
			})
			if err != nil {
				return err
			}

			dependencies.Logger.Log().
				Str("accountID", out.Session.AccountID).
				Str("deviceID", out.Session.DeviceID).
				Str("email", info.Account.Email).
				Bool("success", true).
				Send()

			return nil
		},
	}
}

//nolint:wrapcheck
func testflightAuthRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke",
		Short: "Revoke your TestFlight session credentials",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := dependencies.AppStore.TestFlightRevoke(); err != nil {
				return err
			}

			dependencies.Logger.Log().Bool("success", true).Send()

			return nil
		},
	}
}

//nolint:wrapcheck
func testflightAppsCmd(opts *testFlightOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "apps",
		Aliases: []string{"list", "list-apps"},
		Short:   "List TestFlight apps available to your account",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, err := withTestFlightAccount(cmd.Context(), dependencies.AppStore, opts, func(acc appstore.Account) (appstore.TestFlightListAppsOutput, error) {
				return dependencies.AppStore.TestFlightListApps(appstore.TestFlightListAppsInput{
					Context: cmd.Context(),
					Account: acc,
				})
			})
			if err != nil {
				return err
			}

			dependencies.Logger.Log().
				Int("count", len(out.Apps)).
				Array("apps", appstore.TestFlightApps(out.Apps)).
				Bool("success", true).
				Send()

			return nil
		},
	}
}

//nolint:wrapcheck
func testflightListVersionsCmd(opts *testFlightOptions) *cobra.Command {
	var appID int64

	cmd := &cobra.Command{
		Use:     "list-versions [app-id]",
		Aliases: []string{"versions"},
		Short:   "List available TestFlight versions for an app",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := resolveTestFlightAppID(appID, args)
			if err != nil {
				return err
			}

			out, err := withTestFlightAccount(cmd.Context(), dependencies.AppStore, opts, func(acc appstore.Account) (appstore.TestFlightListVersionsOutput, error) {
				return dependencies.AppStore.TestFlightListVersions(appstore.TestFlightListVersionsInput{
					Context: cmd.Context(),
					Account: acc,
					AppID:   id,
				})
			})
			if err != nil {
				return err
			}

			versions := make([]string, 0, len(out.Versions))
			for _, version := range out.Versions {
				versions = append(versions, version.Name)
			}

			dependencies.Logger.Log().
				Int64("appID", id).
				Strs("versions", versions).
				Bool("success", true).
				Send()

			return nil
		},
	}

	cmd.Flags().Int64VarP(&appID, "app-id", "i", 0, "ID of the target TestFlight app")

	return cmd
}

//nolint:wrapcheck
func testflightLinkCmd(opts *testFlightOptions) *cobra.Command {
	var accept bool

	cmd := &cobra.Command{
		Use:     "link <url-or-code>",
		Aliases: []string{"join"},
		Short:   "Preview or join a TestFlight public invite link",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rawLink := args[0]
			if _, err := appstore.ParseTestFlightPublicLink(rawLink); err != nil {
				return err
			}

			out, err := withTestFlightAccount(cmd.Context(), dependencies.AppStore, opts, func(acc appstore.Account) (appstore.TestFlightPublicLinkOutput, error) {
				return dependencies.AppStore.TestFlightResolvePublicLink(appstore.TestFlightPublicLinkInput{
					Context: cmd.Context(),
					Account: acc,
					Link:    rawLink,
				})
			})
			if err != nil {
				return err
			}

			accepted := false
			if accept {
				if err := out.Link.AvailabilityError(); err != nil {
					return err
				}

				_, err := withTestFlightAccount(cmd.Context(), dependencies.AppStore, opts, func(acc appstore.Account) (struct{}, error) {
					return struct{}{}, dependencies.AppStore.TestFlightAcceptPublicLink(appstore.TestFlightPublicLinkInput{
						Context: cmd.Context(),
						Account: acc,
						Link:    rawLink,
					})
				})
				if err != nil {
					return err
				}

				accepted = true
			}

			event := dependencies.Logger.Log().
				Int64("appID", out.Link.App.ID).
				Str("name", out.Link.App.Name).
				Str("developerName", out.Link.App.ProviderName).
				Str("status", out.Link.Status).
				Bool("accepted", accepted).
				Bool("success", true)

			if out.Link.App.BundleID != "" {
				event.Str("bundleId", out.Link.App.BundleID)
			}
			if out.Link.App.ShareURL != "" {
				event.Str("shareUrl", out.Link.App.ShareURL)
			}
			if len(out.Link.App.Platforms) > 0 {
				b := out.Link.App.Platforms[0].Build
				if out.Link.App.BundleID == "" && b.BundleID != "" {
					event.Str("bundleId", b.BundleID)
				}
				if b.Version != "" {
					event.Str("version", b.Version)
				}
				if b.BuildVersion != "" {
					event.Str("buildVersion", b.BuildVersion)
				}
				if b.Description != "" {
					event.Str("description", b.Description)
				}
				if b.WhatsNew != "" {
					event.Str("whatsNew", b.WhatsNew)
				}
				if b.Expiration != "" {
					event.Str("expiration", b.Expiration)
				}
				if b.FileSizeBytes > 0 {
					event.Int64("fileSizeBytes", b.FileSizeBytes)
				}
			}

			if warning := out.Link.CompatibilityWarning(); warning != "" {
				event.Str("compatibilityWarning", warning)
			}

			event.Send()

			return nil
		},
	}

	cmd.Flags().BoolVar(&accept, "accept", false, "accept the TestFlight invitation after previewing")

	return cmd
}

//nolint:wrapcheck
func testflightDownloadCmd(opts *testFlightOptions) *cobra.Command {
	var (
		appID           int64
		version         string
		outputPath      string
		disableParallel bool
		jsonProgress    bool
	)

	cmd := &cobra.Command{
		Use:   "download [app-id]",
		Short: "Download a TestFlight beta app package",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := resolveTestFlightAppID(appID, args)
			if err != nil {
				return err
			}

			interactive, _ := cmd.Context().Value(interactiveKey).(bool)

			out, err := withTestFlightAccount(cmd.Context(), dependencies.AppStore, opts, func(acc appstore.Account) (appstore.TestFlightDownloadOutput, error) {
				progress, stopProgress := newDownloadProgress(interactive, isJSONOutput(cmd), jsonProgress, cmd.ErrOrStderr())
				defer stopProgress()

				return dependencies.AppStore.TestFlightDownload(appstore.TestFlightDownloadInput{
					Context:                 cmd.Context(),
					Account:                 acc,
					AppID:                   id,
					Version:                 version,
					DeviceID:                opts.udid,
					OutputPath:              outputPath,
					Progress:                progress,
					DisableParallelDownload: disableParallel,
				})
			})
			if err != nil {
				return err
			}

			dependencies.Logger.Log().
				Str("output", out.DestinationPath).
				Int64("appID", out.AppID).
				Str("bundleID", out.BundleID).
				Str("version", out.Version).
				Str("buildVersion", out.BuildVersion).
				Int64("buildID", out.BuildID).
				Bool("success", true).
				Send()

			return nil
		},
	}

	cmd.Flags().Int64VarP(&appID, "app-id", "i", 0, "ID of the target TestFlight app")
	cmd.Flags().StringVar(&version, "version", "", "TestFlight train version to download (defaults to latest)")
	cmd.Flags().StringVarP(&outputPath, "output", "o", "", "destination file or directory for the downloaded IPA")
	cmd.Flags().BoolVar(&disableParallel, "no-parallel", false, "Disable parallel range downloads for large packages")
	cmd.Flags().BoolVar(&jsonProgress, "json-progress", false, "Emit newline-delimited JSON download progress updates to stderr")

	return cmd
}

func resolveTestFlightAppID(flagID int64, args []string) (int64, error) {
	if flagID > 0 {
		return flagID, nil
	}

	if flagID < 0 {
		return 0, errors.New("TestFlight app ID must be positive")
	}

	if len(args) == 0 {
		return 0, errors.New("a TestFlight app ID is required; use --app-id or pass it as an argument")
	}

	raw := strings.TrimSpace(args[0])
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid TestFlight app ID %q; run 'ipatool testflight apps'", raw)
	}

	return id, nil
}

func loginTestFlightWithRefresh(
	ctx context.Context,
	store appstore.AppStore,
	acc *appstore.Account,
	opts *testFlightOptions,
	interactive bool,
	triggerAuthCode bool,
) (appstore.TestFlightLoginOutput, error) {
	var verify func(string) (string, error)
	if interactive {
		verify = func(prompt string) (string, error) {
			return readPrompt(prompt, false)
		}
	}

	loginInput := appstore.TestFlightLoginInput{
		Context:         ctx,
		Account:         *acc,
		AuthCode:        opts.authCode,
		DeviceID:        opts.udid,
		TriggerAuthCode: triggerAuthCode,
		Verify:          verify,
	}

	out, err := store.TestFlightLogin(loginInput)
	if err == nil || (!errors.Is(err, storeauth.ErrNotProvisioned) && !errors.Is(err, appstore.ErrPasswordTokenExpired)) {
		return out, err
	}

	if acc.Email == "" || acc.Password == "" {
		return appstore.TestFlightLoginOutput{}, err
	}

	refreshed, refreshErr := store.Login(appstore.LoginInput{
		Email:    acc.Email,
		Password: acc.Password,
	})
	if refreshErr != nil {
		return appstore.TestFlightLoginOutput{}, fmt.Errorf("refresh App Store authentication for TestFlight: %w", refreshErr)
	}

	*acc = refreshed.Account
	loginInput.Account = *acc

	return store.TestFlightLogin(loginInput)
}

func withTestFlightAccount[Out any](
	ctx context.Context,
	store appstore.AppStore,
	opts *testFlightOptions,
	operation func(appstore.Account) (Out, error),
) (Out, error) {
	var zero Out

	info, err := store.AccountInfo()
	if err != nil {
		return zero, err
	}

	acc := info.Account

	out, err := operation(acc)
	if !errors.Is(err, appstore.ErrTestFlightSessionExpired) {
		return out, err
	}

	interactive, _ := ctx.Value(interactiveKey).(bool)
	if _, loginErr := loginTestFlightWithRefresh(ctx, store, &acc, opts, interactive, false); loginErr != nil {
		if errors.Is(loginErr, appstore.ErrAuthCodeRequired) && !interactive {
			return zero, errors.New("TestFlight authentication requires 2FA; run 'ipatool testflight auth login' or pass '--auth-code'")
		}

		return zero, loginErr
	}

	return operation(acc)
}
