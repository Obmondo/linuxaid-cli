package dnsrepair

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
)

func TestEnsure(t *testing.T) {
	const never = -1

	tests := []struct {
		name string
		// failures is how many lookups fail before DNS works, or never.
		failures    int
		result      shell.Result
		wantRuns    int
		wantLookups int // 0 skips the check
	}{
		{name: "working DNS is left alone", wantLookups: 1},
		{name: "DNS returns after the repair", failures: 3, wantRuns: 1, wantLookups: 4},
		{
			name:        "a failed repair is not waited for",
			failures:    never,
			result:      shell.Result{ExitCode: 1, Err: errors.New("exit status 1")},
			wantRuns:    1,
			wantLookups: 1,
		},
		{name: "waiting for DNS gives up", failures: never, wantRuns: 1},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := newScript(t)
			runner := &shelltest.Recorder{Results: map[string]shell.Result{script: test.result}}
			lookups := 0

			newRepairer(runner, script, func(context.Context) error {
				lookups++
				if test.failures == never || lookups <= test.failures {
					return errors.New("lookup failed")
				}
				return nil
			}).ensure(t.Context())

			if runs := len(runner.Commands()); runs != test.wantRuns {
				t.Errorf("expected %d repair runs, got %d", test.wantRuns, runs)
			}
			if test.wantLookups != 0 && lookups != test.wantLookups {
				t.Errorf("expected %d lookups, got %d", test.wantLookups, lookups)
			}
		})
	}
}

// TestEnsureWithoutScript pins that nodes without the repair script are not touched at all.
func TestEnsureWithoutScript(t *testing.T) {
	runner := &shelltest.Recorder{}

	newRepairer(runner, filepath.Join(t.TempDir(), "missing"), func(context.Context) error {
		t.Error("expected no lookup without the repair script")
		return errors.New("lookup failed")
	}).ensure(t.Context())

	if commands := runner.Commands(); len(commands) != 0 {
		t.Errorf("expected no commands, got %v", commands)
	}
}

func newRepairer(runner shell.Runner, script string, lookup func(context.Context) error) repairer {
	return repairer{
		runner:          runner,
		script:          script,
		lookup:          lookup,
		recoveryTimeout: 100 * time.Millisecond,
		retryInterval:   time.Millisecond,
	}
}

func newScript(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dns-repair")
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}

	return path
}
