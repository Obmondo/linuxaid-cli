package puppet

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
)

func TestOpensourceNodesRunCommandsWithoutWebtee(t *testing.T) {
	recorder := &shelltest.Recorder{}
	service := NewService(nil, recorder, config.Config{Certname: "node01.example", Opensource: true})

	if service.webtee != nil {
		t.Fatal("expected no webtee client on an opensource node")
	}

	if err := service.RunLogged("apt update"); err != nil {
		t.Fatalf("expected apt update to succeed, got %v", err)
	}

	if !recorder.Ran("apt update") {
		t.Errorf("expected apt update to run locally, ran %v", recorder.Commands())
	}
}

func TestCustomersGetAWebteeClient(t *testing.T) {
	service := NewService(nil, &shelltest.Recorder{}, config.Config{Certname: "node01.example"})

	if service.webtee == nil {
		t.Error("expected a webtee client for an Obmondo customer")
	}
}

func TestRunAgentOnOpensourceNodesReturnsPuppetsExitCode(t *testing.T) {
	const command = "puppet agent -t --noop --detailed-exitcodes"

	recorder := &shelltest.Recorder{Results: map[string]shell.Result{
		command: {ExitCode: ExitChanged, Err: errors.New("exit status 2")},
	}}
	service := NewService(nil, recorder, config.Config{Opensource: true})

	if exitCode := service.RunAgent(true, "noop", ""); exitCode != ExitChanged {
		t.Errorf("expected puppet's exit code %d, got %d", ExitChanged, exitCode)
	}

	if !recorder.Ran(command) {
		t.Errorf("expected the run to happen locally, ran %v", recorder.Commands())
	}
}

func TestServedByObmondo(t *testing.T) {
	path := useConfigPath(t)
	if ServedByObmondo() {
		t.Error("a server without puppet is not served by Obmondo")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	for content, want := range map[string]bool{
		"[main]\nserver = customer.puppet.obmondo.com\ncertname = web01.customer\n": true,
		"[agent]\n  server=puppet.obmondo.com\n":                                    true,
		"[main]\nserver = puppet.example.com\n":                                     false,
		"[main]\n# server = customer.puppet.obmondo.com\n":                          false,
		"[main]\nserver = puppet.notobmondo.com\n":                                  false,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := ServedByObmondo(); got != want {
			t.Errorf("ServedByObmondo() = %v, want %v with\n%s", got, want, content)
		}
	}
}

// useConfigPath points puppet.conf into a fresh directory that does not exist yet, as on TurrisOS,
// where the openvox gem does not create /etc/puppetlabs/puppet.
func useConfigPath(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "etc", "puppetlabs", "puppet", "puppet.conf")
	previous := configPath
	configPath = path
	t.Cleanup(func() { configPath = previous })

	return path
}

func assertConfig(t *testing.T, path, want string) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("expected puppet.conf to be written: %v", err)
	}

	if mode := info.Mode(); mode != 0o644 {
		t.Errorf("expected puppet.conf to have mode 0644, got %v", mode)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("could not read puppet.conf: %v", err)
	}

	if !strings.Contains(string(content), want) {
		t.Errorf("expected puppet.conf to contain %q, got %q", want, content)
	}
}

func TestConfigureAgentCreatesTheConfigDirectory(t *testing.T) {
	path := useConfigPath(t)
	service := NewService(nil, &shelltest.Recorder{}, config.Config{
		Certname:      "turris-node.example",
		OpenvoxServer: "https://example.puppet.obmondo.com",
		Opensource:    true,
	})

	if err := service.ConfigureAgent(); err != nil {
		t.Fatalf("expected ConfigureAgent to succeed, got %v", err)
	}

	assertConfig(t, path, "server = example.puppet.obmondo.com\ncertname = turris-node.example\n")
}

func TestConfigureMasterlessCreatesTheConfigDirectory(t *testing.T) {
	path := useConfigPath(t)
	service := NewService(nil, &shelltest.Recorder{}, config.Config{Certname: "turris-node.example", Opensource: true})

	if err := service.ConfigureMasterless(); err != nil {
		t.Fatalf("expected ConfigureMasterless to succeed, got %v", err)
	}

	assertConfig(t, path, "certname = turris-node.example\n")
}

func TestWriteConfigRepairsTheModeOfAnExistingFile(t *testing.T) {
	path := useConfigPath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	// the mode older installers gave puppet.conf: os.FileMode(os.O_TRUNC|os.O_CREATE)
	if err := os.WriteFile(path, []byte("old"), os.FileMode(os.O_TRUNC|os.O_CREATE)); err != nil {
		t.Fatal(err)
	}

	if err := writeConfig(path, "[main]\n"); err != nil {
		t.Fatalf("expected writeConfig to succeed, got %v", err)
	}

	assertConfig(t, path, "[main]\n")
}
