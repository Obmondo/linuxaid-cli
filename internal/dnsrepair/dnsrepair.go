// Package dnsrepair gets DNS working again before a run that needs it, on nodes where LinuxAid
// installed a DNS repair script.
package dnsrepair

import (
	"context"
	"log/slog"
	"net"
	"os"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
)

const (
	lookupHost    = "api.obmondo.com"
	lookupTimeout = 5 * time.Second

	// The resolver needs a moment to answer again after the script restarted it.
	recoveryTimeout = 30 * time.Second
	retryInterval   = 2 * time.Second
)

type repairer struct {
	runner          shell.Runner
	script          string
	lookup          func(ctx context.Context) error
	recoveryTimeout time.Duration
	retryInterval   time.Duration
}

// Ensure checks that DNS works, and otherwise runs the repair script and waits for DNS to return.
// It does nothing on nodes without the script. It only logs its failures: the run's own
// connectivity check decides whether the run can go on.
func Ensure(runner shell.Runner) {
	r := repairer{
		runner:          runner,
		script:          constant.DNSRepairScript,
		lookup:          lookup,
		recoveryTimeout: recoveryTimeout,
		retryInterval:   retryInterval,
	}
	r.ensure(context.Background())
}

func lookup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	_, err := net.DefaultResolver.LookupHost(ctx, lookupHost)

	return err
}

func (r repairer) ensure(ctx context.Context) {
	if _, err := os.Stat(r.script); err != nil {
		return
	}

	err := r.lookup(ctx)
	if err == nil {
		return
	}

	slog.Warn("DNS is not working, running the repair script",
		slog.String("script", r.script), slog.Any("error", err))

	if result := r.runner.Run(r.script); !result.Succeeded() {
		slog.Error("the DNS repair script failed",
			slog.Int("exit_code", result.ExitCode), slog.Any("error", result.Err))
		return
	}

	if err := r.waitForDNS(ctx); err != nil {
		slog.Error("DNS is still not working after the repair", slog.Any("error", err))
		return
	}

	slog.Info("DNS is working again")
}

// waitForDNS retries the lookup until it succeeds, and returns its last error once
// recoveryTimeout has passed.
func (r repairer) waitForDNS(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.recoveryTimeout)
	defer cancel()

	for {
		err := r.lookup(ctx)
		if err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return err
		case <-time.After(r.retryInterval):
		}
	}
}
