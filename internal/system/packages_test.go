package system

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
)

// TestAptCommandsWaitForDpkgLock: a second apt run (a leftover timer, apt-daily, an operator)
// holding the dpkg lock must make the update wait, not fail at once.
func TestAptCommandsWaitForDpkgLock(t *testing.T) {
	runner := &shelltest.Recorder{}

	if err := UpdateSystem(runner, ConstDistributionNameUbuntu); err != nil {
		t.Fatalf("UpdateSystem returned %v", err)
	}

	for _, verb := range []string{" update", " upgrade", " autoremove", " clean"} {
		found := false
		for _, command := range runner.Commands() {
			if !strings.HasPrefix(command, "apt-get ") || !strings.Contains(command, verb) {
				continue
			}
			found = true
			if !strings.Contains(command, "-o DPkg::Lock::Timeout=600") {
				t.Errorf("%q does not wait for the dpkg lock", command)
			}
		}
		if !found {
			t.Errorf("no apt-get%s command ran, got %v", verb, runner.Commands())
		}
	}
}

// TestCleanupFailureIsMarked: autoremove/clean run after the packages are already upgraded. A
// failure there must be distinguishable from a failed upgrade, so the agent-controlled run can
// report the node as updated instead of failed.
func TestCleanupFailureIsMarked(t *testing.T) {
	for _, verb := range []string{" autoremove", " clean"} {
		t.Run(strings.TrimSpace(verb), func(t *testing.T) {
			probe := &shelltest.Recorder{}
			if err := UpdateSystem(probe, ConstDistributionNameUbuntu); err != nil {
				t.Fatalf("probe: %v", err)
			}
			results := map[string]shell.Result{}
			for _, command := range probe.Commands() {
				if strings.Contains(command, verb) {
					results[command] = shell.Result{Err: errors.New("boom")}
				}
			}

			err := UpdateSystem(&shelltest.Recorder{Results: results}, ConstDistributionNameUbuntu)
			if !errors.Is(err, ErrPostUpgradeCleanup) {
				t.Fatalf("expected ErrPostUpgradeCleanup, got %v", err)
			}
		})
	}
}

// TestUpgradeFailureIsNotCleanup: a failed upgrade must never look like a cleanup failure.
func TestUpgradeFailureIsNotCleanup(t *testing.T) {
	probe := &shelltest.Recorder{}
	if err := UpdateSystem(probe, ConstDistributionNameUbuntu); err != nil {
		t.Fatalf("probe: %v", err)
	}
	results := map[string]shell.Result{}
	for _, command := range probe.Commands() {
		if strings.Contains(command, " upgrade") {
			results[command] = shell.Result{ExitCode: 100}
		}
	}

	err := UpdateSystem(&shelltest.Recorder{Results: results}, ConstDistributionNameUbuntu)
	if err == nil || errors.Is(err, ErrPostUpgradeCleanup) {
		t.Fatalf("expected a non-cleanup error, got %v", err)
	}
}

// lockedRunner fails command with result until it has been tried failures times.
type lockedRunner struct {
	shelltest.Recorder
	command  string
	result   shell.Result
	failures int
	tries    int
}

func (r *lockedRunner) Capture(command string) shell.Result {
	if command == r.command {
		if r.tries++; r.tries <= r.failures {
			return r.result
		}
	}
	return r.Recorder.Capture(command)
}

// TestDebianUpdateWaitsForLocks: dpkg ignores DPkg::Lock::Timeout, and that option does not cover
// the package lists lock either.
func TestDebianUpdateWaitsForLocks(t *testing.T) {
	orig := lockRetryInterval
	t.Cleanup(func() { lockRetryInterval = orig })
	lockRetryInterval = time.Microsecond

	exit := func(code int, output string) shell.Result {
		return shell.Result{ExitCode: code, Err: errors.New("exit status"), Output: output}
	}
	dpkgLocked := exit(2, "dpkg: error: dpkg frontend lock was locked by another process with pid 812\n")
	listsLocked := exit(100, "E: Could not get lock /var/lib/apt/lists/lock. It is held by process 812 (apt-get)\n")
	const forever = 1 << 30

	for _, tc := range []struct {
		name      string
		command   string
		result    shell.Result
		failures  int
		wantTries int
		wantErr   bool
	}{
		{"dpkg lock released", dpkgConfigureCmd, dpkgLocked, 3, 4, false},
		{"dpkg broken, not locked", dpkgConfigureCmd, exit(2, "dpkg: error: parsing file"), forever, 1, true},
		{"lists lock released", aptUpdateCmd, listsLocked, 3, 4, false},
		{"lists not fetched", aptUpdateCmd, exit(100, "E: Failed to fetch"), forever, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &lockedRunner{command: tc.command, result: tc.result, failures: tc.failures}

			err := UpdateSystem(runner, ConstDistributionNameUbuntu)
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if runner.tries != tc.wantTries {
				t.Errorf("ran %d times, want %d", runner.tries, tc.wantTries)
			}
		})
	}
}

// TestLockWaitEnds: a lock that is never released fails the update instead of hanging it.
func TestLockWaitEnds(t *testing.T) {
	origInterval, origTimeout := lockRetryInterval, lockWaitTimeout
	t.Cleanup(func() { lockRetryInterval, lockWaitTimeout = origInterval, origTimeout })
	lockRetryInterval, lockWaitTimeout = time.Microsecond, 5*time.Microsecond

	runner := &lockedRunner{command: dpkgConfigureCmd, failures: 1 << 30, result: shell.Result{
		ExitCode: 2, Err: errors.New("exit status 2"), Output: "dpkg: error: dpkg frontend lock was locked by another process with pid 812",
	}}
	if err := UpdateSystem(runner, ConstDistributionNameUbuntu); err == nil {
		t.Error("expected an error once the wait is over")
	}
	if runner.tries != 6 {
		t.Errorf("ran %d times, want 6", runner.tries)
	}
}
