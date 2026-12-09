package main

import (
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/certs"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/logger"
)

var Version string

// cfg is the resolved configuration for this run, assembled once from the flags and environment
// and passed into the workflows; nothing below cmd/ reads them for itself.
var cfg config.Config

var (
	debugFlag         bool
	rebootFlag        bool
	certnameFlag      string
	openvoxServerFlag string
	skipOpenvoxFlag   bool
)

var rootCmd = &cobra.Command{
	Use:   "linuxaid-cli",
	Short: "Manage your server with linuxaid-cli",
	Example: `
	$ linuxaid-cli run-openvox --certname web01.example
	$ linuxaid-cli system-update --certname web01.example --no-reboot
	`,
	Version: Version,
	CompletionOptions: cobra.CompletionOptions{
		HiddenDefaultCmd: true,
	},
	PersistentPreRun: func(cmd *cobra.Command, _ []string) {
		logger.InitLogger(nil, config.IsDebug())

		// Print version first
		slog.Info("linuxaid-cli", slog.String("version", cmd.Root().Version))

		// Get certname from the machine's certificates, the flag, or the environment
		cfg = config.Load()
		cfg.Certname = certs.GetCertname(cfg.Certname)
		if cfg.Certname == "" {
			slog.Error("failed to fetch the certname")
			os.Exit(1)
		}

	},
}

func init() {
	v := config.GetViperInstance()

	rootCmd.PersistentFlags().BoolVar(&debugFlag, constant.CobraFlagDebug, false, "Enable debug logs")
	rootCmd.PersistentFlags().StringVar(&certnameFlag, constant.CobraFlagCertname, "", "Certificate name (required)")
	rootCmd.PersistentFlags().StringVar(&openvoxServerFlag, constant.CobraFlagOpenvoxServer, "", "Puppet server hostname (overrides customer settings)")
	rootCmd.PersistentFlags().String(constant.CobraFlagTextfileCollectorDir, "", "node_exporter textfile collector directory to write metrics to (none are written when empty)")

	// Bind flags to viper
	v.BindPFlag(constant.CobraFlagDebug, rootCmd.PersistentFlags().Lookup(constant.CobraFlagDebug))
	v.BindPFlag(constant.CobraFlagCertname, rootCmd.PersistentFlags().Lookup(constant.CobraFlagCertname))
	v.BindPFlag(constant.CobraFlagOpenvoxServer, rootCmd.PersistentFlags().Lookup(constant.CobraFlagOpenvoxServer))
	v.BindPFlag(constant.CobraFlagTextfileCollectorDir, rootCmd.PersistentFlags().Lookup(constant.CobraFlagTextfileCollectorDir))

	// Bind environment variables
	v.BindEnv(constant.CobraFlagDebug)
	v.BindEnv(constant.CobraFlagCertname)
	v.BindEnv(constant.CobraFlagOpenvoxServer, "PUPPET_SERVER")
	v.BindEnv(constant.CobraFlagTextfileCollectorDir, "TEXTFILE_COLLECTOR_DIR")

}

func main() {
	//nolint:reassign
	// By default, parent's PersistentPreRun gets overridden by a child's PersistentPreRun.
	// We want to disable this overriding behaviour and chain all the PersistentPreRuns.
	// REFERENCE : https://github.com/spf13/cobra/pull/2044.
	cobra.EnableTraverseRunHooks = true

	if err := rootCmd.Execute(); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}
