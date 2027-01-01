package shell

import (
	"strings"
	"testing"
)

// TestCaptureKeepsStderrOfFailedCommand: callers tell a held package manager lock from other
// failures by what the command printed to stderr.
func TestCaptureKeepsStderrOfFailedCommand(t *testing.T) {
	result := New().Capture(`sh -c "echo 'locked by another process' >&2; exit 2"`)

	if result.ExitCode != 2 || result.Err == nil {
		t.Errorf("expected exit code 2 and an error, got %+v", result)
	}
	if !strings.Contains(result.Output, "locked by another process") {
		t.Errorf("expected stderr in the output, got %q", result.Output)
	}
}
