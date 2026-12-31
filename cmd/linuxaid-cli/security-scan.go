package main

import (
	"context"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/app"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	api "gitea.obmondo.com/EnableIT/linuxaid-cli/internal/obmondo"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/puppet"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/securityscan"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/system"
)

var (
	securityScanInput  app.SecurityScanInput
	securityScanAPIURL string
)

var securityScanCmd = &cobra.Command{
	Use:   "security-scan",
	Short: "Scan this server once for known vulnerabilities and weak configuration",
	Long: `Scan this server once for known vulnerabilities and weak configuration, and get the report by mail.
No Obmondo account is needed. The scan installs the Wazuh agent, which stays installed but stopped until
you run "linuxaid-cli security-scan cleanup".`,
	Example: `
	$ linuxaid-cli security-scan
	$ linuxaid-cli security-scan --yes --email admin@example.com
	$ linuxaid-cli security-scan --yes --code 123456
	`,
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: withSecurityScan(func(ctx context.Context, scan *app.SecurityScan) error {
		return scan.Run(ctx, securityScanInput)
	}),
}

var securityScanStatusCmd = &cobra.Command{
	Use:           "status",
	Short:         "Wait for the report of a scan whose command ended early, then stop the agent",
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: withSecurityScan(func(ctx context.Context, scan *app.SecurityScan) error {
		return scan.Status(ctx)
	}),
}

var securityScanCleanupCmd = &cobra.Command{
	Use:           "cleanup",
	Short:         "Remove the Wazuh agent that the scan installed",
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: withSecurityScan(func(ctx context.Context, scan *app.SecurityScan) error {
		return scan.Cleanup(ctx, securityScanInput.Yes)
	}),
}

// withSecurityScan builds the workflow for this server. Its context ends with ctrl-c, so a command
// that is stopped halfway still says how to go on.
func withSecurityScan(run func(context.Context, *app.SecurityScan) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		if err := system.RequireRootUser(); err != nil {
			return err
		}
		if err := system.LoadOSRelease(); err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// A lost connection does not end the command, so it can still stop the agent after the
		// report. Caught rather than ignored: the agent it starts would inherit an ignored signal.
		signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP)

		apiURL := securityScanAPIURL
		if apiURL == "" {
			apiURL = api.GetObmondoURL()
		}

		return run(ctx, &app.SecurityScan{
			API:              securityscan.NewClient(apiURL),
			Agent:            securityscan.NewAgent(shell.New()),
			State:            constant.SecurityScanStateFile,
			In:               cmd.InOrStdin(),
			Out:              cmd.OutOrStdout(),
			Distribution:     system.OSRelease("ID"),
			DistributionLike: system.OSRelease("ID_LIKE"),
			Architecture:     runtime.GOARCH,
			Managed:          puppet.ServedByObmondo() && !cfg.Opensource,
		})
	}
}

func init() {
	all := securityScanCmd.PersistentFlags()
	all.BoolVarP(&securityScanInput.Yes, constant.CobraFlagYes, "y", false, "Do not ask for confirmation")
	all.StringVar(&securityScanAPIURL, constant.CobraFlagAPIURL, "", "Address of the Obmondo API, for tests")
	_ = all.MarkHidden(constant.CobraFlagAPIURL)

	f := securityScanCmd.Flags()
	f.StringVar(&securityScanInput.Email, constant.CobraFlagEmail, "", "Address the code and the report are mailed to")
	f.StringVar(&securityScanInput.Code, constant.CobraFlagCode, "", "Code from the mail, to go on with a scan that was started without a terminal")
	f.BoolVar(&securityScanInput.ContactConsent, constant.CobraFlagContact, false, "Allow Obmondo to contact you about the results")
	securityScanCmd.MarkFlagsMutuallyExclusive(constant.CobraFlagEmail, constant.CobraFlagCode)

	securityScanCmd.AddCommand(securityScanStatusCmd, securityScanCleanupCmd)
	rootCmd.AddCommand(securityScanCmd)
}
