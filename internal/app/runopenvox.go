package app

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	api "gitea.obmondo.com/EnableIT/linuxaid-cli/internal/obmondo"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/checkconnectivity"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/puppet"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	commandRunOpenvox   = "run-openvox"
	commandSystemUpdate = "system-update"

	environmentMetricName         = "obmondo_environment_fetch_failed"
	environmentMetricHelp         = "Whether the last run of the command could not get its service window or puppet environment from Obmondo (1) or could (0)"
	environmentMetricCommandLabel = "command"
	environmentMetricFilePattern  = "obmondo_environment_%s.prom"
)

// OpenvoxRun carries the per-run flags of the run-openvox command.
type OpenvoxRun struct {
	// Environment is the puppet environment for this run only: empty asks the API in
	// agent mode, and uses the default in apply mode.
	Environment string
	// Tags restricts the run to a subset of the catalog.
	Tags string
	// Enforce applies changes (--no-noop) instead of the default report-only (--noop).
	Enforce bool
	// Apply compiles the catalog locally from a cloned control-repo instead of asking
	// a puppetserver.
	Apply bool
	// EnvironmentPath holds the cloned puppet environments (apply mode).
	EnvironmentPath string
	// HieraConfig is the global-layer hiera.yaml (apply mode); empty uses the
	// environment's own hierarchy only.
	HieraConfig string
}

// runPuppet executes a puppet command and maps its exit status. Shared by agent and apply mode.
func runPuppet(runner shell.Runner, puppetCmd string) error {
	// Unlike system-update, failed resources do not fail this run: only puppet.ExitFailed is an
	// error, and any other non-zero code but puppet.ExitChanged is logged as a warning.
	slog.Info("executing the puppet command", slog.String("command", puppetCmd))
	result := runner.Run(puppetCmd)
	if result.Err != nil {
		if result.ExitCode == puppet.ExitFailed {
			slog.Error("puppet command execution failed", slog.Any("status", result.Err))
			return result.Err
		}

		if result.ExitCode != puppet.ExitChanged {
			slog.Warn("puppet run succeeded, but with failures", slog.Any("status", result.Err))
		}
	}

	slog.Info("completed the puppet command execution")
	return nil
}

// runOpenvoxAgent runs the puppet agent against the puppetserver: report-only (--noop),
// or applying changes when enforce is set.
func runOpenvoxAgent(runner shell.Runner, cfg config.Config, environment, tags string, enforce bool) error {
	// Report-only by default; enforce applies changes and asks for detailed exit codes.
	agentCmd := "/opt/puppetlabs/bin/puppet agent -t --noop"
	if enforce {
		agentCmd = "/opt/puppetlabs/bin/puppet agent -t --no-noop --detailed-exitcodes"
	}
	// The agent decides the environment: the ENC no longer sends one, and puppet.conf no longer
	// pins one, so an environment missing here would leave the run on puppet's own default.
	if environment != "" {
		agentCmd += " --environment " + environment
	}
	// An explicit --puppet-server/PUPPET_SERVER override must reach the agent
	// too, otherwise it keeps using the server from puppet.conf.
	if server := cfg.OpenvoxServer; server != "" {
		if h := extractHostname(server); h != "" {
			server = h
		}
		agentCmd += " --server " + server
	}
	// --tag restricts the run to a subset of the catalog; without it the agent applies everything.
	if tags != "" {
		agentCmd += " --tags " + tags
	}

	return runPuppet(runner, agentCmd)
}

// applyOpenvox runs masterless puppet apply against the environment cloned under
// environmentPath. The environment's own environment.conf, hiera.yaml and ENC drive the
// modulepath, hierarchy and node parameters, exactly as on an opensource puppetserver;
// hieraConfig injects the Helm-values data as the (higher-precedence) global hiera layer.
func applyOpenvox(runner shell.Runner, enforce bool, environmentPath, environment, hieraConfig string) error {
	sitePP := filepath.Join(environmentPath, environment, "manifests", "site.pp")
	if _, err := os.Stat(sitePP); err != nil {
		return fmt.Errorf("site.pp not found at %s, is the control-repo cloned: %w", sitePP, err)
	}

	args := []string{
		"/opt/puppetlabs/bin/puppet", "apply",
		"--detailed-exitcodes",
		"--environmentpath", environmentPath,
		"--environment", environment,
	}
	// Without the ENC's parameters, LinuxAid's hiera.yaml fails on undefined variables.
	enc := filepath.Join(environmentPath, environment, constant.MasterlessENC)
	if _, err := os.Stat(enc); err == nil {
		args = append(args, "--node_terminus", "exec", "--external_nodes", enc)
	}
	if hieraConfig != "" {
		args = append(args, "--hiera_config", hieraConfig)
	}
	if !enforce {
		args = append(args, "--noop")
	}
	args = append(args, sitePP)

	slog.Info("executing the puppet apply command", slog.Bool("enforce", enforce), slog.String("environment", environment))
	return runPuppet(runner, strings.Join(args, " "))
}

// Entry point
// RunOpenvox performs one puppet agent run. As with SystemUpdate, nil means "nothing more to do"
// rather than "everything succeeded": the paths that give up quietly keep their exit 0.
func RunOpenvox(cfg config.Config, opts OpenvoxRun) error {
	if err := puppet.LoadPuppetEnv(); err != nil {
		return err
	}

	obmondoAPI := api.NewObmondoClient(api.GetObmondoURL(), false, cfg.Certname)

	// Opensource nodes are not registered with Obmondo, so the API would
	// reject every call; skip them instead of logging errors on each run.
	opensource := cfg.Opensource
	if opensource {
		slog.Info("opensource mode, skipping Obmondo API calls")
	}

	certname := cfg.Certname

	// Masterless mode: the catalog is compiled locally from the cloned repo, so there is no
	// puppetserver to resolve or reach, and the environment is the cloned directory rather
	// than something the API decides.
	if opts.Apply {
		environment := opts.Environment
		if environment == "" {
			environment = constant.DefaultOpenvoxEnv
		}

		if !opensource {
			// nolint:errcheck
			obmondoAPI.ServerPing()
		}

		if err := applyOpenvox(shell.New(), opts.Enforce, opts.EnvironmentPath, environment, opts.HieraConfig); err != nil {
			slog.Error("unable to run puppet apply", slog.String("error", err.Error()))
		}

		if !opensource {
			// nolint:errcheck
			obmondoAPI.UpdatePuppetLastRunReport()
		}

		return nil
	}

	prometheusHost, puppetServerHost := resolveCustomerURLs(obmondoAPI, cfg)
	slog.Info("resolved customer URLs",
		slog.String("prometheus", prometheusHost),
		slog.String("puppet_server", puppetServerHost))

	// The connectivity check targets Obmondo hosts (api, prometheus), which
	// are only relevant for nodes registered with a token.
	if !opensource {
		allAPIReachable := checkconnectivity.CheckTCPConnection(prometheusHost, puppetServerHost)
		if !allAPIReachable {
			slog.Error("unable to connect to required hosts, aborting",
				slog.String("prometheus", prometheusHost),
				slog.String("puppet_server", puppetServerHost))
			return nil
		}

		// nolint:errcheck
		obmondoAPI.ServerPing()
	}

	environment := resolveOpenvoxEnvironment(obmondoAPI, certname, opts.Environment, opensource, cfg.TextfileCollectorDir)
	slog.Info("resolved puppet environment", slog.String("environment", environment))

	// Need to have case here later in future, when we migrate the endpoints in go-api
	if err := runOpenvoxAgent(shell.New(), cfg, environment, opts.Tags, opts.Enforce); err != nil {
		slog.Error("unable to run the puppet agent", slog.String("error", err.Error()))
	}

	if !opensource {
		// nolint:errcheck
		obmondoAPI.UpdatePuppetLastRunReport()
	}

	return nil
}

// resolveOpenvoxEnvironment decides which puppet environment this run uses:
//
//  1. --environment/-E, for a one-off run against another branch or tag. It is never sent to the
//     API, so it applies to this run only. The flag is read straight from cobra rather than
//     through viper, whose AutomaticEnv would otherwise let a stray ENVIRONMENT variable pin
//     every run.
//  2. the environment the API resolved for this certname: the pinned override, or the latest
//     linuxaid release.
//  3. the default environment, when the flag is unset and the API cannot be reached.
func resolveOpenvoxEnvironment(obmondoAPI api.ObmondoClient, certname, flagEnvironment string, opensource bool, metricsDir string) string {
	if flagEnvironment != "" {
		slog.Info("using the environment given on the command line", slog.String("environment", flagEnvironment))
		return flagEnvironment
	}

	if opensource {
		return constant.DefaultOpenvoxEnv
	}

	environment, err := fetchServerEnvironment(obmondoAPI, certname)
	environmentMetric{dir: metricsDir, command: commandRunOpenvox}.write(err != nil)
	if err != nil {
		slog.Warn("could not fetch the environment from Obmondo, falling back to the default",
			slog.Any("error", err), slog.String("environment", constant.DefaultOpenvoxEnv))
		return constant.DefaultOpenvoxEnv
	}

	return environment
}

// fetchServerEnvironment asks Obmondo for the puppet environment of the node. Obmondo answers an
// empty environment when it cannot decide one, which counts as a failure the same as a failed call.
func fetchServerEnvironment(obmondoAPI api.ObmondoClient, certname string) (string, error) {
	environment, err := obmondoAPI.GetServerEnvironment(certname)
	if err == nil && environment == "" {
		err = errors.New("obmondo resolved no puppet environment")
	}
	if err != nil {
		return "", err
	}

	return environment, nil
}

// environmentMetric reports, per command, whether the last run could get what it needs from
// Obmondo. Without it the failure is silent: system-update gives the run up and run-openvox falls
// back to the default environment, both with exit 0. Each command has its own file, so a
// run-openvox that succeeds minutes later does not clear what a system-update reported.
type environmentMetric struct {
	dir     string
	command string
}

// write is best-effort: a run must not fail over a metric. Without a directory nothing is written,
// as on nodes where LinuxAid runs no node_exporter.
func (m environmentMetric) write(failed bool) {
	if m.dir == "" {
		return
	}

	gauge := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: environmentMetricName, Help: environmentMetricHelp}, []string{environmentMetricCommandLabel})
	value := 0.0
	if failed {
		value = 1
	}
	gauge.WithLabelValues(m.command).Set(value)

	registry := prometheus.NewRegistry()
	registry.MustRegister(gauge)
	file := filepath.Join(m.dir, fmt.Sprintf(environmentMetricFilePattern, m.command))
	if err := prometheus.WriteToTextfile(file, registry); err != nil {
		slog.Warn("failed to write the environment metric", slog.String("file", file), slog.String("error", err.Error()))
	}
}
