package system

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
)

// UpdateSystem performs a system update based on the specified Linux distribution.
//
// It returns ErrUnknownDistribution, having run nothing, for a distribution it has no case for.
//
// This function accepts a `distribution` string representing the type of Linux distribution that needs
// to be updated. Depending on the distribution provided, it will invoke the appropriate update function.
func UpdateSystem(runner shell.Runner, distribution string) error {
	switch distribution {
	case ConstDistributionNameUbuntu, ConstDistributionNameDebian:
		return updateDebian(runner)
	case ConstDistributionNameSLES:
		return updateSUSE(runner)
	case ConstDistributionNameCentOS, ConstDistributionNameRHEL, ConstDistributionNameRocky:
		return updateRedHat(runner)
	case ConstDistributionNameTurrisOS:
		return updateTurris(runner)
	default:
		return fmt.Errorf("%w: %q", ErrUnknownDistribution, distribution)
	}
}

// DEBIAN_FRONTEND=noninteractive only covers debconf questions. dpkg asks its own
// question when a package ships a new version of a config file that was changed
// locally (e.g. /etc/systemd/resolved.conf managed by LinuxAid), and with no stdin
// that question aborts the whole upgrade. confdef/confold keep the local file.
const (
	dpkgConfigureCmd = "env LC_ALL=C dpkg --force-confdef --force-confold --configure -a"
	aptUpgradeCmd    = "apt-get " + aptLockTimeout + " -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold --with-new-pkgs upgrade -y"
	aptUpdateCmd     = "apt-get " + aptLockTimeout + " update"
	aptAutoremoveCmd = "apt-get " + aptLockTimeout + " autoremove -y"
	aptCleanCmd      = "apt-get " + aptLockTimeout + " clean"

	// aptLockTimeout makes apt wait up to 10 minutes for the dpkg lock instead of failing at
	// once when another apt run (apt-daily, an operator, an older update job) holds it.
	aptLockTimeout = "-o DPkg::Lock::Timeout=600"
)

// dpkg has no lock timeout of its own, and apt's DPkg::Lock::Timeout does not cover the package
// lists lock. Commands that need either are retried for as long as apt waits for the dpkg lock.
// Variables so tests do not wait.
var (
	lockWaitTimeout   = 10 * time.Minute
	lockRetryInterval = 10 * time.Second
)

// dpkgExitFatal is dpkg's exit status for a fatal error, a held lock among them.
const dpkgExitFatal = 2

// ErrUnknownDistribution is returned for a distribution UpdateSystem cannot update.
var ErrUnknownDistribution = errors.New("unknown distribution")

// ErrPostUpgradeCleanup marks a failure in the cache cleanup that runs after the packages were
// upgraded (autoremove, clean). The node is updated by then, so callers that only care about the
// upgrade, such as an agent-controlled run, can treat it as a warning.
var ErrPostUpgradeCleanup = errors.New("post-upgrade cleanup failed")

// RefreshAptLists runs apt-get update, waiting while another apt run holds the package lists lock.
func RefreshAptLists(runner shell.Runner) error {
	result := captureWaitingForLock(runner, aptUpdateCmd, aptListsLockHeld)
	if !result.Succeeded() {
		return fmt.Errorf("apt-get update failed: exit status %d: %s", result.ExitCode, strings.TrimSpace(result.Output))
	}

	return nil
}

// captureWaitingForLock runs command, and runs it again while lockHeld says that it failed on a
// lock, for up to lockWaitTimeout.
func captureWaitingForLock(runner shell.Runner, command string, lockHeld func(shell.Result) bool) shell.Result {
	for waited := time.Duration(0); ; waited += lockRetryInterval {
		result := runner.Capture(command)
		if result.Succeeded() || !lockHeld(result) || waited >= lockWaitTimeout {
			return result
		}

		slog.Info("another package manager holds the lock; waiting", slog.String("command", command))
		time.Sleep(lockRetryInterval)
	}
}

// dpkgLockHeld matches "dpkg: error: dpkg frontend lock was locked by another process with pid N"
// and the wording of older versions, "... is locked by another process".
func dpkgLockHeld(result shell.Result) bool {
	return result.ExitCode == dpkgExitFatal && strings.Contains(result.Output, "locked by another process")
}

// aptListsLockHeld matches "E: Could not get lock /var/lib/apt/lists/lock. It is held by process N".
// The path is the same in every language.
func aptListsLockHeld(result shell.Result) bool {
	return strings.Contains(result.Output, "/lists/lock")
}

func updateDebian(runner shell.Runner) error {
	slog.Info("running apt update/upgrade/autoremove")

	if err := os.Setenv("DEBIAN_FRONTEND", "noninteractive"); err != nil {
		return fmt.Errorf("could not set DEBIAN_FRONTEND: %w", err)
	}

	// Finish any package left half-configured by an earlier interrupted run,
	// otherwise apt refuses to upgrade.
	if result := captureWaitingForLock(runner, dpkgConfigureCmd, dpkgLockHeld); !result.Succeeded() {
		slog.Error("failed to configure pending packages", slog.Any("error", result.Err),
			slog.Int("exit_code", result.ExitCode), slog.String("output", result.Output))
		return fmt.Errorf("dpkg --configure -a failed: exit status %d", result.ExitCode)
	}

	if err := RefreshAptLists(runner); err != nil {
		slog.Error("failed to update all repositories", slog.Any("error", err))
	}

	upgrade := runner.Run(aptUpgradeCmd)
	if upgrade.Err != nil {
		slog.Error("failed to upgrade all packages", slog.Any("error", upgrade.Err))
		return upgrade.Err
	}

	if upgrade.ExitCode != 0 {
		slog.Error("exiting, apt update failed")
		return fmt.Errorf("apt-get update and upgrade failed: exit status %d", upgrade.ExitCode)
	}

	if autoremove := runner.Run(aptAutoremoveCmd); autoremove.Err != nil {
		slog.Error("failed to remove unused dependencies", slog.Any("error", autoremove.Err))
		return fmt.Errorf("%w: apt-get autoremove: %w", ErrPostUpgradeCleanup, autoremove.Err)
	}

	if clean := runner.Run(aptCleanCmd); clean.Err != nil {
		slog.Error("failed to clean apt cache", slog.Any("error", clean.Err))
		return fmt.Errorf("%w: apt-get clean: %w", ErrPostUpgradeCleanup, clean.Err)
	}

	return nil
}

func updateSUSE(runner shell.Runner) error {
	slog.Info("running zypper refresh/update")

	if result := runner.Quiet("zypper refresh"); result.Err != nil {
		slog.Error("failed to refresh all repositories", slog.Any("error", result.Err))
	}

	update := runner.Run("zypper update -y")
	if update.Err != nil {
		slog.Error("failed to update all repositories", slog.Any("error", update.Err))
		return update.Err
	}

	if update.ExitCode != 0 {
		slog.Error("exiting, suse update failed")
		return fmt.Errorf("suse update failed: exit status %d", update.ExitCode)
	}

	if clean := runner.Run("zypper clean --all"); clean.Err != nil {
		slog.Error("failed to clean zypper cache", slog.Any("error", clean.Err))
		return fmt.Errorf("%w: zypper clean: %w", ErrPostUpgradeCleanup, clean.Err)
	}

	return nil
}

func updateRedHat(runner shell.Runner) error {
	slog.Info("running yum repolist/update")

	if result := runner.Quiet("yum repolist"); result.Err != nil {
		slog.Error("failed to fetch all repositories", slog.Any("error", result.Err))
	}

	update := runner.Run("yum update -y")
	if update.Err != nil {
		slog.Error("failed to update all packages", slog.Any("error", update.Err))
		return update.Err
	}

	if update.ExitCode != 0 {
		slog.Error("exiting, yum update failed")
		return fmt.Errorf("yum update failed: exit status %d", update.ExitCode)
	}

	if clean := runner.Run("yum clean all"); clean.Err != nil {
		slog.Error("failed to clean yum cache", slog.Any("error", clean.Err))
		return fmt.Errorf("%w: yum clean: %w", ErrPostUpgradeCleanup, clean.Err)
	}

	return nil
}

func updateTurris(runner shell.Runner) error {
	slog.Info("running pkgupdate --batch --no-immediate-reboot")

	update := runner.Run("pkgupdate --batch --no-immediate-reboot")
	if update.Err != nil {
		slog.Error("failed to update turris os packages", slog.Any("error", update.Err))
		return update.Err
	}

	if update.ExitCode != 0 {
		slog.Error("exiting, pkgupdate failed")
		return fmt.Errorf("pkgupdate failed: exit status %d", update.ExitCode)
	}

	return nil
}
