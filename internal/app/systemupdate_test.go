package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/system"
)

// agentControlledRunner returns a recorder and the distribution commands for an Ubuntu host.
func agentControlledRunner(t *testing.T, results map[string]shell.Result) (*shelltest.Recorder, system.CertificateManagerCommands) {
	t.Helper()
	system.SetOSReleaseForTest(t, map[string]string{"ID": system.ConstDistributionNameUbuntu})

	runner := &shelltest.Recorder{Results: results}
	cmds, err := system.IsSupportedOS(runner)
	if err != nil {
		t.Fatalf("IsSupportedOS: %v", err)
	}

	return runner, cmds
}

// TestAgentControlledWritesResultAndNeverReboots: in a kubeaid-agent run the CLI updates the
// packages, writes whether a reboot is needed and leaves the reboot to people. The function
// takes no Obmondo client, so it cannot touch the service window.
func TestAgentControlledWritesResultAndNeverReboots(t *testing.T) {
	runner, cmds := agentControlledRunner(t, nil)
	resultFile := filepath.Join(t.TempDir(), "run", "node-update.json")

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, resultFile); err != nil {
		t.Fatalf("runAgentControlled: %v", err)
	}

	raw, err := os.ReadFile(resultFile)
	if err != nil {
		t.Fatalf("result file not written: %v", err)
	}
	var got system.RebootCheck
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("result file is not RebootCheck JSON: %v (%s)", err, raw)
	}
	for _, key := range []string{`"reboot_required"`, `"reason"`, `"running_kernel"`, `"installed_kernel"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("result %s lacks %s", raw, key)
		}
	}

	if runner.Ran("reboot") {
		t.Errorf("agent-controlled run must never reboot, ran %v", runner.Commands())
	}
	if !runner.Ran("upgrade") {
		t.Errorf("expected the package upgrade to run, got %v", runner.Commands())
	}
}

// TestAgentControlledFailsOnAptError: kubeaid-agent stops its run on a non-zero exit, so an
// apt failure must surface as an error and leave no result behind.
func TestAgentControlledFailsOnAptError(t *testing.T) {
	results := map[string]shell.Result{}
	for _, command := range upgradeCommandsFor(t) {
		results[command] = shell.Result{ExitCode: 100}
	}
	runner, cmds := agentControlledRunner(t, results)
	resultFile := filepath.Join(t.TempDir(), "node-update.json")

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, resultFile); err == nil {
		t.Fatal("expected an apt failure to be returned")
	}
	if _, err := os.Stat(resultFile); !os.IsNotExist(err) {
		t.Errorf("expected no result file after a failed update, stat err = %v", err)
	}
}

// TestAgentControlledRequiresResultFile: without a result file kubeaid-agent cannot learn the
// outcome, so the run refuses to start rather than update blind.
func TestAgentControlledRequiresResultFile(t *testing.T) {
	runner, cmds := agentControlledRunner(t, nil)

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, ""); err == nil {
		t.Fatal("expected an error without a result file")
	}
	if len(runner.Commands()) != 0 {
		t.Errorf("expected nothing to run, got %v", runner.Commands())
	}
}

// upgradeCommandsFor returns the apt upgrade command UpdateSystem issues on Ubuntu.
func upgradeCommandsFor(t *testing.T) []string {
	t.Helper()
	probe := &shelltest.Recorder{}
	if err := system.UpdateSystem(probe, system.ConstDistributionNameUbuntu); err != nil {
		t.Fatalf("probe UpdateSystem: %v", err)
	}
	var out []string
	for _, command := range probe.Commands() {
		if strings.Contains(command, " upgrade") {
			out = append(out, command)
		}
	}
	return out
}

// TestAgentControlledCleanupFailureStillWritesResult: autoremove/clean run after the upgrade.
// Failing there must not mark the node failed, so the run warns, writes the result and exits 0.
func TestAgentControlledCleanupFailureStillWritesResult(t *testing.T) {
	results := map[string]shell.Result{}
	for _, command := range commandsContaining(t, " autoremove") {
		results[command] = shell.Result{Err: errors.New("autoremove broke")}
	}
	runner, cmds := agentControlledRunner(t, results)
	resultFile := filepath.Join(t.TempDir(), "node-update.json")

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, resultFile); err != nil {
		t.Fatalf("expected a cleanup failure to be a warning, got %v", err)
	}
	if _, err := os.Stat(resultFile); err != nil {
		t.Fatalf("expected a result file after a cleanup failure: %v", err)
	}
}

// TestAgentControlledSkipsSeparateRepoListUpdate: the plain `apt update` has no lock timeout
// and is fatal, so apt-daily holding the lists lock would fail the Job before any upgrade.
// updateDebian already runs apt-get update with the lock timeout.
func TestAgentControlledSkipsSeparateRepoListUpdate(t *testing.T) {
	runner, cmds := agentControlledRunner(t, nil)

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, filepath.Join(t.TempDir(), "r.json")); err != nil {
		t.Fatalf("runAgentControlled: %v", err)
	}
	for _, command := range runner.Commands() {
		if command == "apt update" {
			t.Errorf("agent-controlled run must not call the lock-less %q, got %v", command, runner.Commands())
		}
	}
}

// TestAgentControlledRebootCheckFailureWritesConservativeResult: the packages are updated by
// then, so a failed reboot check must not fail the node. Report a reboot as needed, so ops look.
func TestAgentControlledRebootCheckFailureWritesConservativeResult(t *testing.T) {
	orig := checkReboot
	t.Cleanup(func() { checkReboot = orig })
	checkReboot = func(shell.Runner, string) (system.RebootCheck, error) {
		return system.RebootCheck{}, errors.New("uname failed")
	}
	runner, cmds := agentControlledRunner(t, nil)
	resultFile := filepath.Join(t.TempDir(), "node-update.json")

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, resultFile); err != nil {
		t.Fatalf("expected a reboot-check failure to be a warning, got %v", err)
	}
	raw, err := os.ReadFile(resultFile)
	if err != nil {
		t.Fatalf("result file not written: %v", err)
	}
	var got system.RebootCheck
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("bad JSON %s: %v", raw, err)
	}
	if !got.Required || got.Reason != system.RebootReasonUnknown {
		t.Errorf("expected reboot_required with reason %q, got %+v", system.RebootReasonUnknown, got)
	}
}

// TestValidateSystemUpdateConfig: --agent-controlled without a result file (flag or RESULT_FILE)
// fails before the run starts.
func TestValidateSystemUpdateConfig(t *testing.T) {
	cases := []struct {
		name    string
		cfg     config.Config
		wantErr bool
	}{
		{"plain run", config.Config{}, false},
		{"agent with result file", config.Config{AgentControlled: true, ResultFile: "/opt/obmondo/run/r.json"}, false},
		{"agent without result file", config.Config{AgentControlled: true}, true},
		{"result file alone", config.Config{ResultFile: "/x"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSystemUpdateConfig(tc.cfg); (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

// commandsContaining returns the commands UpdateSystem issues on Ubuntu that contain substring.
func commandsContaining(t *testing.T, substring string) []string {
	t.Helper()
	probe := &shelltest.Recorder{}
	if err := system.UpdateSystem(probe, system.ConstDistributionNameUbuntu); err != nil {
		t.Fatalf("probe UpdateSystem: %v", err)
	}
	var out []string
	for _, command := range probe.Commands() {
		if strings.Contains(command, substring) {
			out = append(out, command)
		}
	}
	return out
}

// TestAgentControlledFailsWithoutFreshLists: upgrading on stale lists finds nothing to do, which
// must not be reported as an updated node.
func TestAgentControlledFailsWithoutFreshLists(t *testing.T) {
	results := map[string]shell.Result{}
	for _, command := range commandsContaining(t, " update") {
		results[command] = shell.Result{ExitCode: 100, Err: errors.New("exit status 100"), Output: "E: Failed to fetch"}
	}
	runner, cmds := agentControlledRunner(t, results)
	resultFile := filepath.Join(t.TempDir(), "node-update.json")

	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, resultFile); err == nil {
		t.Fatal("expected a failed apt-get update to be returned")
	}
	if runner.Ran(" upgrade") {
		t.Errorf("expected no upgrade on stale lists, got %v", runner.Commands())
	}
	if _, err := os.Stat(resultFile); !os.IsNotExist(err) {
		t.Errorf("expected no result file, stat err = %v", err)
	}
}

// TestAgentControlledRefreshesListsBeforeCaCertificates: installing a missing ca-certificates from
// empty or old lists fails.
func TestAgentControlledRefreshesListsBeforeCaCertificates(t *testing.T) {
	runner, cmds := agentControlledRunner(t, map[string]shell.Result{
		"dpkg-query -W ca-certificates openssl": {ExitCode: 1},
	})
	if err := runAgentControlled(runner, cmds, system.ConstDistributionNameUbuntu, filepath.Join(t.TempDir(), "r.json")); err != nil {
		t.Fatalf("runAgentControlled: %v", err)
	}

	refresh, install := -1, -1
	for i, command := range runner.Commands() {
		if refresh == -1 && strings.HasSuffix(command, " update") {
			refresh = i
		}
		if strings.Contains(command, "install -y ca-certificates") {
			install = i
		}
	}
	if refresh == -1 || install == -1 || refresh > install {
		t.Errorf("expected apt-get update before the ca-certificates install, got %v", runner.Commands())
	}
}

// TestAgentControlledFailsOnDistributionItCannotUpdate: Oracle Linux passes IsSupportedOS, and an
// empty ID is what a lost os-release looks like. Neither may be reported as updated.
func TestAgentControlledFailsOnDistributionItCannotUpdate(t *testing.T) {
	for _, distribution := range []string{system.ConstDistributionNameOracleLinux, ""} {
		runner, cmds := agentControlledRunner(t, nil)
		resultFile := filepath.Join(t.TempDir(), "node-update.json")

		err := runAgentControlled(runner, cmds, distribution, resultFile)
		if !errors.Is(err, system.ErrUnknownDistribution) {
			t.Errorf("%q: expected ErrUnknownDistribution, got %v", distribution, err)
		}
		if _, err := os.Stat(resultFile); !os.IsNotExist(err) {
			t.Errorf("%q: expected no result file, stat err = %v", distribution, err)
		}
	}
}
