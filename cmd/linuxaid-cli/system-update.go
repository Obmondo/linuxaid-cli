package main

import (
	"log/slog"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/app"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"

	"github.com/spf13/cobra"
)

const defaultSecurityExporterURL = "http://127.254.254.254:63396"

var (
	securityExporterURLFlag string
	agentControlledFlag     bool
	resultFileFlag          string
)

var systemUpdateCmd = &cobra.Command{
	Use:     "system-update",
	Short:   "Execute system-update command",
	Long:    "A longer description of system-update command",
	Example: `$ linuxaid-cli system-update --certname web01.example --no-reboot`,
	PreRunE: func(*cobra.Command, []string) error {
		if err := app.ValidateSystemUpdateConfig(cfg); err != nil {
			return err
		}
		if cfg.SkipOpenvox {
			slog.Info("Openvox-agent run will be skipped")
		}
		return nil
	},
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(*cobra.Command, []string) error {
		return app.SystemUpdate(cfg)
	},
}

func init() {
	rootCmd.AddCommand(systemUpdateCmd)

	systemUpdateCmd.Flags().BoolVar(&rebootFlag, constant.CobraFlagNoReboot, false, "Set this flag to prevent reboot (default will reboot)")
	systemUpdateCmd.Flags().BoolVar(&skipOpenvoxFlag, constant.CobraFlagSkipOpenvox, false, "Set this flag to prevent running openvox")
	systemUpdateCmd.Flags().StringVar(&securityExporterURLFlag, constant.CobraFlagSecurityExporterURL, defaultSecurityExporterURL, "Security exporter URL")
	systemUpdateCmd.Flags().BoolVar(&agentControlledFlag, constant.CobraFlagAgentControlled, false, "Run for kubeaid-agent: update packages only, no service window, no OpenVox, never reboot")
	systemUpdateCmd.Flags().StringVar(&resultFileFlag, constant.CobraFlagResultFile, "", "With --agent-controlled: write whether a reboot is needed to this file as JSON")

	// Bind flags to viper
	v := config.GetViperInstance()
	v.BindPFlag(constant.CobraFlagNoReboot, systemUpdateCmd.Flags().Lookup(constant.CobraFlagNoReboot))
	v.BindPFlag(constant.CobraFlagSkipOpenvox, systemUpdateCmd.Flags().Lookup(constant.CobraFlagSkipOpenvox))
	v.BindPFlag(constant.CobraFlagSecurityExporterURL, systemUpdateCmd.Flags().Lookup(constant.CobraFlagSecurityExporterURL))
	v.BindPFlag(constant.CobraFlagAgentControlled, systemUpdateCmd.Flags().Lookup(constant.CobraFlagAgentControlled))
	v.BindPFlag(constant.CobraFlagResultFile, systemUpdateCmd.Flags().Lookup(constant.CobraFlagResultFile))

	// Bind environment variables
	v.BindEnv(constant.CobraFlagNoReboot, "NO_REBOOT")
	v.BindEnv(constant.CobraFlagSkipOpenvox, "SKIP_OPENVOX")
	v.BindEnv(constant.CobraFlagSecurityExporterURL, "SECURITY_EXPORTER_URL")
	v.BindEnv(constant.CobraFlagAgentControlled, "AGENT_CONTROLLED")
	v.BindEnv(constant.CobraFlagResultFile, "RESULT_FILE")
}
