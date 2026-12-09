package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/mock"
	api "gitea.obmondo.com/EnableIT/linuxaid-cli/internal/obmondo"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
)

// failingEnvironmentClient stands in for an unreachable Obmondo API.
type failingEnvironmentClient struct {
	api.ObmondoClient
}

func (*failingEnvironmentClient) GetServerEnvironment(_ string) (string, error) {
	return "", errors.New("api is unreachable")
}

// emptyEnvironmentClient answers without resolving an environment.
type emptyEnvironmentClient struct {
	api.ObmondoClient
}

func (*emptyEnvironmentClient) GetServerEnvironment(_ string) (string, error) {
	return "", nil
}

// windowClient answers the service window poll with a fixed window or error, and the environment
// request with a fixed environment or error.
type windowClient struct {
	api.ObmondoClient
	window         *api.ServiceWindow
	windowErr      error
	environment    string
	environmentErr error
}

func (c *windowClient) GetServiceWindowStatus() (*api.ServiceWindow, error) {
	return c.window, c.windowErr
}

func (c *windowClient) GetServerEnvironment(_ string) (string, error) {
	return c.environment, c.environmentErr
}

func readEnvironmentMetric(t *testing.T, dir, command string) string {
	t.Helper()

	written, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf(environmentMetricFilePattern, command)))
	if err != nil {
		t.Fatalf("metric file not written: %v", err)
	}
	for _, line := range strings.Split(string(written), "\n") {
		if sample, found := strings.CutPrefix(line, fmt.Sprintf("%s{%s=%q} ", environmentMetricName, environmentMetricCommandLabel, command)); found {
			return sample
		}
	}
	t.Fatalf("no sample for %s in %q", command, written)

	return ""
}

func TestSystemUpdatePreflight(t *testing.T) {
	openWindow := func(tag string) *api.ServiceWindow {
		return &api.ServiceWindow{IsWindowOpen: true, DoesWindowExist: true, WindowType: "adhoc", Timezone: "UTC", Linux: &api.LinuxWindowDetails{LinuxAidTag: tag}}
	}
	unreachable := errors.New("api is unreachable")

	tests := []struct {
		name            string
		client          *windowClient
		runOpenvox      bool
		wantProceed     bool
		wantEnvironment string
		wantMetric      string
	}{
		{name: "the window poll fails: give up and report it", client: &windowClient{windowErr: unreachable}, runOpenvox: true, wantMetric: "1"},
		{name: "no window is open: give up, nothing to report", client: &windowClient{window: &api.ServiceWindow{}}, runOpenvox: true, wantMetric: "0"},
		{name: "the environment request fails: give up and report it", client: &windowClient{window: openWindow(""), environmentErr: unreachable}, runOpenvox: true, wantMetric: "1"},
		{name: "obmondo resolves no environment: give up and report it", client: &windowClient{window: openWindow("")}, runOpenvox: true, wantMetric: "1"},
		{name: "obmondo answers the environment: go ahead", client: &windowClient{window: openWindow(""), environment: "v1_2_3"}, runOpenvox: true, wantProceed: true, wantEnvironment: "v1_2_3", wantMetric: "0"},
		{name: "the window pins a tag: go ahead without asking", client: &windowClient{window: openWindow("v2.0.0"), environmentErr: unreachable}, runOpenvox: true, wantProceed: true, wantEnvironment: "v2_0_0", wantMetric: "0"},
		{name: "openvox is not run: go ahead without an environment", client: &windowClient{window: openWindow(""), environmentErr: unreachable}, wantProceed: true, wantMetric: "0"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			_, environment, proceed := systemUpdatePreflight(test.client, config.Config{Certname: "node.customer", TextfileCollectorDir: dir}, test.runOpenvox)
			if proceed != test.wantProceed || environment != test.wantEnvironment {
				t.Errorf("expected proceed=%v environment=%q, got proceed=%v environment=%q", test.wantProceed, test.wantEnvironment, proceed, environment)
			}
			if metric := readEnvironmentMetric(t, dir, commandSystemUpdate); metric != test.wantMetric {
				t.Errorf("expected the metric at %s, got %s", test.wantMetric, metric)
			}
		})
	}
}

func TestSystemUpdateMetricClearsOnTheNextAnsweredRun(t *testing.T) {
	cfg := config.Config{Certname: "node.customer", TextfileCollectorDir: t.TempDir()}

	systemUpdatePreflight(&windowClient{windowErr: errors.New("api is unreachable")}, cfg, true)
	if metric := readEnvironmentMetric(t, cfg.TextfileCollectorDir, commandSystemUpdate); metric != "1" {
		t.Fatalf("expected the metric at 1 after a failed run, got %s", metric)
	}

	resolveOpenvoxEnvironment(&windowClient{environment: "v1_2_3"}, cfg.Certname, "", false, cfg.TextfileCollectorDir)
	if metric := readEnvironmentMetric(t, cfg.TextfileCollectorDir, commandSystemUpdate); metric != "1" {
		t.Fatalf("a run-openvox that got its answer cleared the system-update metric")
	}

	systemUpdatePreflight(&windowClient{window: &api.ServiceWindow{}}, cfg, true)
	if metric := readEnvironmentMetric(t, cfg.TextfileCollectorDir, commandSystemUpdate); metric != "0" {
		t.Errorf("expected the metric back at 0 once obmondo answers, got %s", metric)
	}
}

func TestRunOpenvoxEnvironmentMetric(t *testing.T) {
	tests := []struct {
		name       string
		client     api.ObmondoClient
		wantMetric string
	}{
		{name: "an answered environment", client: &windowClient{environment: "v1_2_3"}, wantMetric: "0"},
		{name: "an unreachable api", client: &failingEnvironmentClient{}, wantMetric: "1"},
		{name: "an unresolved environment", client: &emptyEnvironmentClient{}, wantMetric: "1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			resolveOpenvoxEnvironment(test.client, "node.customer", "", false, dir)
			if metric := readEnvironmentMetric(t, dir, commandRunOpenvox); metric != test.wantMetric {
				t.Errorf("expected the metric at %s, got %s", test.wantMetric, metric)
			}
		})
	}
}

func TestNoMetricWithoutCollectorDir(t *testing.T) {
	t.Chdir(t.TempDir())
	systemUpdatePreflight(&windowClient{windowErr: errors.New("api is unreachable")}, config.Config{Certname: "node.customer"}, true)
	resolveOpenvoxEnvironment(&failingEnvironmentClient{}, "node.customer", "", false, "")

	if files, _ := os.ReadDir("."); len(files) != 0 {
		t.Errorf("expected no metric file without a collector directory, found %d", len(files))
	}
}

func TestResolveOpenvoxEnvironment(t *testing.T) {
	const certname = "hostname.example"

	tests := []struct {
		name       string
		flagValue  string
		client     api.ObmondoClient
		opensource bool
		expected   string
	}{
		{
			name:      "the flag wins over the environment set in Obmondo",
			flagValue: "testing",
			client:    mock.NewMockObmondoClient(),
			expected:  "testing",
		},
		{
			name:     "without the flag the environment comes from Obmondo",
			client:   mock.NewMockObmondoClient(),
			expected: mock.MockServerEnvironment,
		},
		{
			name:     "an unreachable api falls back to the default environment",
			client:   &failingEnvironmentClient{},
			expected: constant.DefaultOpenvoxEnv,
		},
		{
			name:     "an unresolved environment falls back to the default environment",
			client:   &emptyEnvironmentClient{},
			expected: constant.DefaultOpenvoxEnv,
		},
		{
			// opensource nodes are not registered with Obmondo, so they never call the API
			name:       "opensource nodes use the default environment",
			client:     &failingEnvironmentClient{},
			opensource: true,
			expected:   constant.DefaultOpenvoxEnv,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			environment := resolveOpenvoxEnvironment(test.client, certname, test.flagValue, test.opensource, "")
			if environment != test.expected {
				t.Errorf("expected environment %q, got %q", test.expected, environment)
			}
		})
	}
}

func TestExtractHostname(t *testing.T) {
	tests := []struct {
		name     string
		rawURL   string
		expected string
	}{
		{"https URL", "https://prom-test.obmondo.com", "prom-test.obmondo.com"},
		{"https URL with port", "https://prom-test.obmondo.com:9090", "prom-test.obmondo.com"},
		{"https URL with path", "https://prom-test.obmondo.com/api/v1", "prom-test.obmondo.com"},
		{"http URL", "http://prometheus.local:9090", "prometheus.local"},
		{"empty string", "", ""},
		{"bare hostname (no scheme)", "prom-test.obmondo.com", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractHostname(tt.rawURL)
			if got != tt.expected {
				t.Errorf("extractHostname(%q) = %q, want %q", tt.rawURL, got, tt.expected)
			}
		})
	}
}

// mockSettingsClient is a mock that returns configurable customer settings.
type mockSettingsClient struct {
	mock.MockObmondoClient
	settings *api.CustomerSettings
	err      error
}

func (m *mockSettingsClient) GetCustomerSettings(_ string) (*api.CustomerSettings, error) {
	return m.settings, m.err
}

func TestResolveCustomerURLs(t *testing.T) {
	defaultPuppetServer := constant.DefaultPuppetServerCustomerID + constant.DefaultPuppetServerDomainSuffix

	t.Run("returns custom URLs when settings exist", func(t *testing.T) {
		client := &mockSettingsClient{
			settings: &api.CustomerSettings{
				CustomerID: "enableit",
				LinuxAid: &api.LinuxAidSettings{
					PrometheusURL:   "https://prom-test.obmondo.com",
					PuppetserverURL: "https://enableit.puppet.obmondo.com",
				},
			},
		}
		promHost, puppetHost := resolveCustomerURLs(client, config.Config{Certname: "testserver.enableit"})
		if promHost != "prom-test.obmondo.com" {
			t.Errorf("prometheus host = %q, want %q", promHost, "prom-test.obmondo.com")
		}
		if puppetHost != "enableit.puppet.obmondo.com" {
			t.Errorf("puppet server host = %q, want %q", puppetHost, "enableit.puppet.obmondo.com")
		}
	})

	t.Run("returns defaults when linuxaid settings are nil", func(t *testing.T) {
		client := &mockSettingsClient{
			settings: &api.CustomerSettings{
				CustomerID: "enableit",
				LinuxAid:   nil,
			},
		}
		promHost, puppetHost := resolveCustomerURLs(client, config.Config{Certname: "testserver.enableit"})
		if promHost != defaultPrometheusHost {
			t.Errorf("prometheus host = %q, want default %q", promHost, defaultPrometheusHost)
		}
		if puppetHost != defaultPuppetServer {
			t.Errorf("puppet server host = %q, want default %q", puppetHost, defaultPuppetServer)
		}
	})

	t.Run("returns defaults when API call fails", func(t *testing.T) {
		client := &mockSettingsClient{
			settings: nil,
			err:      errors.New("connection refused"),
		}
		promHost, puppetHost := resolveCustomerURLs(client, config.Config{Certname: "testserver.enableit"})
		if promHost != defaultPrometheusHost {
			t.Errorf("prometheus host = %q, want default %q", promHost, defaultPrometheusHost)
		}
		if puppetHost != defaultPuppetServer {
			t.Errorf("puppet server host = %q, want default %q", puppetHost, defaultPuppetServer)
		}
	})

	t.Run("returns defaults when certname has no customer ID", func(t *testing.T) {
		client := &mockSettingsClient{
			settings: &api.CustomerSettings{},
		}

		promHost, puppetHost := resolveCustomerURLs(client, config.Config{})
		if promHost != defaultPrometheusHost {
			t.Errorf("prometheus host = %q, want default %q", promHost, defaultPrometheusHost)
		}
		if puppetHost != defaultPuppetServer {
			t.Errorf("puppet server host = %q, want default %q", puppetHost, defaultPuppetServer)
		}
	})

	t.Run("uses default for prometheus when only puppetserver is set", func(t *testing.T) {
		client := &mockSettingsClient{
			settings: &api.CustomerSettings{
				CustomerID: "enableit",
				LinuxAid: &api.LinuxAidSettings{
					PuppetserverURL: "https://custom.puppet.server.com",
				},
			},
		}
		promHost, puppetHost := resolveCustomerURLs(client, config.Config{Certname: "testserver.enableit"})
		if promHost != defaultPrometheusHost {
			t.Errorf("prometheus host = %q, want default %q", promHost, defaultPrometheusHost)
		}
		if puppetHost != "custom.puppet.server.com" {
			t.Errorf("puppet server host = %q, want %q", puppetHost, "custom.puppet.server.com")
		}
	})

	t.Run("uses default for puppetserver when only prometheus is set", func(t *testing.T) {
		client := &mockSettingsClient{
			settings: &api.CustomerSettings{
				CustomerID: "enableit",
				LinuxAid: &api.LinuxAidSettings{
					PrometheusURL: "https://custom-prom.example.com:9090",
				},
			},
		}
		promHost, puppetHost := resolveCustomerURLs(client, config.Config{Certname: "testserver.enableit"})
		if promHost != "custom-prom.example.com" {
			t.Errorf("prometheus host = %q, want %q", promHost, "custom-prom.example.com")
		}
		if puppetHost != defaultPuppetServer {
			t.Errorf("puppet server host = %q, want default %q", puppetHost, defaultPuppetServer)
		}
	})
}

func TestResolveSystemUpdateEnvironment(t *testing.T) {
	const certname = "hostname.example"

	window := func(windowType, tag string) *api.ServiceWindow {
		return &api.ServiceWindow{
			IsWindowOpen:    true,
			DoesWindowExist: true,
			WindowType:      windowType,
			Timezone:        "UTC",
			Linux:           &api.LinuxWindowDetails{LinuxAidTag: tag},
		}
	}
	automaticWindow := func(tag string) *api.ServiceWindow { return window(constant.ServiceWindowTypeAutomatic, tag) }
	adhocWindow := func(tag string) *api.ServiceWindow { return window("adhoc", tag) }

	tests := []struct {
		name          string
		serviceWindow *api.ServiceWindow
		client        api.ObmondoClient
		opensource    bool
		expected      string
		wantErr       bool
	}{
		{
			name:          "an automatic window pins the environment for the run",
			serviceWindow: automaticWindow("v11.0.0"),
			client:        mock.NewMockObmondoClient(),
			expected:      "v11_0_0",
		},
		{
			name:          "an automatic window without a tag falls back to the API",
			serviceWindow: automaticWindow(""),
			client:        mock.NewMockObmondoClient(),
			expected:      mock.MockServerEnvironment,
		},
		{
			name:          "an adhoc window pins the environment for the run",
			serviceWindow: adhocWindow("v11.0.0"),
			client:        mock.NewMockObmondoClient(),
			expected:      "v11_0_0",
		},
		{
			name:          "an adhoc window without a tag falls back to the API",
			serviceWindow: adhocWindow(""),
			client:        mock.NewMockObmondoClient(),
			expected:      mock.MockServerEnvironment,
		},
		{
			// opensource nodes are not registered with Obmondo, so nothing pins a tag for them
			name:          "opensource nodes use the default environment",
			serviceWindow: automaticWindow("v11.0.0"),
			client:        mock.NewMockObmondoClient(),
			opensource:    true,
			expected:      constant.DefaultOpenvoxEnv,
		},
		{
			name:          "an unreachable API skips the update instead of using the default environment",
			serviceWindow: automaticWindow(""),
			client:        &failingEnvironmentClient{},
			wantErr:       true,
		},
		{
			name:          "an unresolved environment skips the update instead of using the default environment",
			serviceWindow: automaticWindow(""),
			client:        &emptyEnvironmentClient{},
			wantErr:       true,
		},
		{
			name:          "no window at all falls back to the API",
			serviceWindow: nil,
			client:        mock.NewMockObmondoClient(),
			expected:      mock.MockServerEnvironment,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			environment, err := resolveSystemUpdateEnvironment(test.client, certname, test.serviceWindow, test.opensource)
			if test.wantErr {
				if err == nil {
					t.Errorf("expected an error, got environment %q", environment)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if environment != test.expected {
				t.Errorf("expected environment %q, got %q", test.expected, environment)
			}
		})
	}
}

// TestRunOpenvoxAgentBuildsCommand pins how the agent command line is assembled from the
// environment, the puppet server override and the --tag flag.
func TestRunOpenvoxAgentBuildsCommand(t *testing.T) {
	tests := []struct {
		name        string
		cfg         config.Config
		environment string
		tags        string
		enforce     bool
		wantContain []string
		wantAbsent  string
	}{
		{
			name:        "no tag runs the full catalog",
			environment: "testing",
			wantContain: []string{"puppet agent -t --noop", "--environment testing"},
			wantAbsent:  "--tags",
		},
		{
			name:        "a tag restricts the run",
			environment: "testing",
			tags:        "nginx",
			wantContain: []string{"--environment testing", "--tags nginx"},
		},
		{
			name:        "comma-separated tags are passed through verbatim",
			tags:        "nginx,postfix",
			wantContain: []string{"--tags nginx,postfix"},
		},
		{
			name:        "enforce applies changes with detailed exit codes",
			environment: "testing",
			enforce:     true,
			wantContain: []string{"puppet agent -t --no-noop --detailed-exitcodes", "--environment testing"},
			wantAbsent:  "--noop",
		},
		{
			name:        "the puppet server override reaches the agent alongside the tag",
			cfg:         config.Config{OpenvoxServer: "https://puppet.example.com"},
			tags:        "nginx",
			wantContain: []string{"--server puppet.example.com", "--tags nginx"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &shelltest.Recorder{}

			if err := runOpenvoxAgent(runner, test.cfg, test.environment, test.tags, test.enforce); err != nil {
				t.Fatalf("runOpenvoxAgent returned %v", err)
			}

			commands := runner.Commands()
			if len(commands) != 1 {
				t.Fatalf("expected exactly one command, got %v", commands)
			}

			for _, want := range test.wantContain {
				if !strings.Contains(commands[0], want) {
					t.Errorf("expected command %q to contain %q", commands[0], want)
				}
			}

			if test.wantAbsent != "" && strings.Contains(commands[0], test.wantAbsent) {
				t.Errorf("expected command %q not to contain %q", commands[0], test.wantAbsent)
			}
		})
	}
}

// TestApplyOpenvoxUsesEnvironmentENC pins that masterless apply takes the node parameters from
// the control-repo's ENC when it ships one, and applies without an ENC otherwise.
func TestApplyOpenvoxUsesEnvironmentENC(t *testing.T) {
	tests := []struct {
		name    string
		withENC bool
	}{
		{name: "the control-repo ENC supplies the node parameters", withENC: true},
		{name: "a control-repo without an ENC applies without one", withENC: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			environmentPath := t.TempDir()
			manifests := filepath.Join(environmentPath, "master", "manifests")
			if err := os.MkdirAll(manifests, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(manifests, "site.pp"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			enc := filepath.Join(environmentPath, "master", constant.MasterlessENC)
			if test.withENC {
				if err := os.WriteFile(enc, nil, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			runner := &shelltest.Recorder{}
			if err := applyOpenvox(runner, false, environmentPath, "master", ""); err != nil {
				t.Fatalf("applyOpenvox returned %v", err)
			}

			commands := runner.Commands()
			if len(commands) != 1 {
				t.Fatalf("expected exactly one command, got %v", commands)
			}

			wantENC := "--node_terminus exec --external_nodes " + enc
			if got := strings.Contains(commands[0], wantENC); got != test.withENC {
				t.Errorf("command %q contains %q = %t, want %t", commands[0], wantENC, got, test.withENC)
			}
		})
	}
}
