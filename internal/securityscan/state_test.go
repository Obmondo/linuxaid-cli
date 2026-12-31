package securityscan

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStateIsPrivateAndSurvives(t *testing.T) {
	file := StateFile(filepath.Join(t.TempDir(), "obmondo", "security-scan.json"))
	if _, err := file.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want fs.ErrNotExist without a scan, got %v", err)
	}

	want := State{ScanID: "id", Secret: "sec", ServerName: "scan-ab", DeadlineAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), AgentInstalled: true}
	if err := file.Save(want); err != nil {
		t.Fatal(err)
	}
	if got, err := file.Load(); err != nil || got != want {
		t.Errorf("Load() = %+v, %v", got, err)
	}
	info, err := os.Stat(string(file))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("only root may read the state, got %v, %v", info.Mode(), err)
	}

	if err := file.Delete(); err != nil {
		t.Fatal(err)
	}
	if err := file.Delete(); err != nil {
		t.Errorf("deleting twice is fine, got %v", err)
	}
	if _, err := file.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the state must be gone, got %v", err)
	}
}
