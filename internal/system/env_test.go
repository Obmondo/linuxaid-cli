package system

import (
	"os"
	"testing"
)

// Fields of /etc/os-release must not reach the process environment, or every command run from
// here inherits them: a VERSION variable broke the gitlab-ce postinst.
func TestLoadOSReleaseLeavesEnvironmentAlone(t *testing.T) {
	if _, err := os.Stat(osReleasePath); err != nil {
		t.Skipf("no %s on this machine", osReleasePath)
	}

	for _, name := range []string{"ID", "NAME", "VERSION", "VERSION_ID"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}

	if err := LoadOSRelease(); err != nil {
		t.Fatal(err)
	}

	if OSRelease("ID") == "" {
		t.Errorf("expected ID from %s", osReleasePath)
	}

	for _, name := range []string{"ID", "NAME", "VERSION", "VERSION_ID"} {
		if value, ok := os.LookupEnv(name); ok {
			t.Errorf("%s leaked into the environment as %q", name, value)
		}
	}
}

func TestSetOSReleaseForTest(t *testing.T) {
	SetOSReleaseForTest(t, map[string]string{"ID": ConstDistributionNameTurrisOS})

	if got := OSRelease("ID"); got != ConstDistributionNameTurrisOS {
		t.Errorf("expected %q, got %q", ConstDistributionNameTurrisOS, got)
	}

	if err := RequireOSName(); err == nil {
		t.Error("expected an error for a missing NAME")
	}
}
