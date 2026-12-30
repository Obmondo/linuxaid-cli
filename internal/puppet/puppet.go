package puppet

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/config"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/constant"
	api "gitea.obmondo.com/EnableIT/linuxaid-cli/internal/obmondo"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/system"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/webtee"
)

// aioBinary is where the openvox agent package installs puppet.
const aioBinary = "/opt/puppetlabs/bin/puppet"

// configPath is the puppet.conf the installer writes; a variable only so tests can point it elsewhere.
var configPath = constant.PuppetConfig

// Binary returns the puppet executable: the agent package's, or else the one on PATH, where the
// openvox gem puts it on TurrisOS. found is false when there is neither, and path is then the
// package's, so a caller that runs it anyway fails with a path worth reading.
func Binary() (path string, found bool) {
	if _, err := os.Stat(aioBinary); err == nil {
		return aioBinary, true
	}

	if path, err := exec.LookPath("puppet"); err == nil {
		return path, true
	}

	return aioBinary, false
}

type Service struct {
	runner        shell.Runner
	webtee        *webtee.Webtee
	apiClient     api.ObmondoClient
	certName      string
	openvoxServer string
	opensource    bool
}

// NewService initializes a new Puppet service instance. Only Obmondo customers get a webtee client:
// opensource nodes are not registered with Obmondo, so RunLogged runs their commands locally.
func NewService(apiClient api.ObmondoClient, runner shell.Runner, cfg config.Config) *Service {
	service := &Service{
		runner:        runner,
		apiClient:     apiClient,
		certName:      cfg.Certname,
		openvoxServer: cfg.OpenvoxServer,
		opensource:    cfg.Opensource,
	}

	if !cfg.Opensource {
		service.webtee = webtee.NewWebtee(apiClient)
	}

	return service
}

// RunLogged runs a command whose output is worth keeping: through webtee, which streams it to
// Obmondo, for customers, and locally for opensource nodes.
func (s *Service) RunLogged(command string) error {
	if s.opensource {
		return s.runner.Run(command).Err
	}

	return s.webtee.RemoteLogObmondo([]string{command}, s.certName)
}

// Enable agent
func (s *Service) EnableAgent() error {
	result := s.runner.Quiet("puppet agent --enable")
	if result.Err != nil {
		return fmt.Errorf("failed to enable puppet agent: %w", result.Err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("puppet agent enable exited with non-zero status")
	}
	slog.Info("successfully enabled puppet")
	return nil
}

// Disable puppet-agent service (sanity-check)
func (s *Service) DisableAgentService() error {
	// There is no init script named unattended-upgrades, and puppet in /etc/init.d/ in TurrisOS system
	if system.OSRelease("ID") != system.ConstDistributionNameTurrisOS {
		// Disable unattended-upgrades so puppet-agent package does not update
		if err := s.RunLogged("puppet resource service unattended-upgrades ensure=stopped enable=false"); err != nil {
			return err
		}

		// Stop puppet agent service, since we manage it via run_puppet service
		if err := s.RunLogged("puppet resource service puppet ensure=stopped enable=false"); err != nil {
			return err
		}

		slog.Debug("puppet agent service disabled")
	}

	return nil
}

// Disable agent with message
func (s *Service) DisableAgent(msg string) error {
	cmd := fmt.Sprintf("puppet agent --disable '%s'", msg)
	result := s.runner.Quiet(cmd)
	if result.Err != nil {
		return fmt.Errorf("failed to disable puppet agent: %w", result.Err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("puppet agent disable exited with non-zero status")
	}
	slog.Info("successfully disabled puppet")
	return nil
}

// RunAgent runs the puppet agent. The environment is passed on the command line rather than read
// from puppet.conf, which no longer pins one: the caller decides which environment a run uses.
// With remoteLog, a customer's run is streamed to Obmondo and only reports success (0) or
// ExitFailed; every other run returns puppet's own exit code.
func (s *Service) RunAgent(remoteLog bool, noopMode, environment string) int {
	cmd := fmt.Sprintf("puppet agent -t --%s --detailed-exitcodes", noopMode)
	if environment != "" {
		cmd += " --environment " + environment
	}
	if remoteLog && !s.opensource {
		if err := s.RunLogged(cmd); err != nil {
			slog.Error("remote-logged puppet run failed", slog.Any("error", err))
			return ExitFailed
		}

		return 0
	}

	slog.Info("running puppet agent", slog.String("mode", noopMode))
	result := s.runner.Run(cmd)
	if result.Err != nil && !Succeeded(result.ExitCode) {
		slog.Error("stdout error", slog.Any("error", result.Err))
	}

	return result.ExitCode
}

// Check if agent is running
func (s *Service) IsAgentRunning() bool {
	_, err := os.Stat(constant.AgentRunningLockFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			slog.Debug("puppet lock file not found")
			//nolint:errcheck // a diagnostic echo failing must not mask the real error
			_ = s.RunLogged("echo lock file not found")
			return false
		}
		slog.Debug("error checking lock file", slog.Any("error", err))
		//nolint:errcheck // a diagnostic echo failing must not mask the real error
		_ = s.RunLogged("echo error checking lock file")
		return false
	}
	return true
}

// Wait until agent stops (or timeout)
func (s *Service) WaitForAgent(timeoutSeconds int) {
	timeout := time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
	for s.IsAgentRunning() {
		if time.Now().After(timeout) {
			slog.Warn("puppet still running, aborting wait")
			break
		}
		time.Sleep(constant.SleepTime * time.Second)
	}
}

// ServedByObmondo reports whether this node's puppet.conf names a puppetserver of Obmondo.
func ServedByObmondo() bool {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(raw)) {
		key, value, _ := strings.Cut(line, "=")
		if strings.TrimSpace(key) == "server" && strings.HasSuffix(strings.TrimSpace(value), ".obmondo.com") {
			return true
		}
	}

	return false
}

// Configure agent
func (s *Service) ConfigureAgent() error {
	// no environment here on purpose: pinning one in puppet.conf would compete with the
	// environment the caller passes to each run, and the two would eventually disagree
	cfg := `[main]
server = %s
certname = %s
stringify_facts = false
masterport = 443

[agent]
report = true
pluginsync = true
noop = true
`
	server := s.openvoxServer
	if parsed, err := url.Parse(server); err == nil && parsed.Hostname() != "" {
		server = parsed.Hostname()
	}
	content := fmt.Sprintf(cfg, server, s.certName)
	if err := writeConfig(configPath, content); err != nil {
		//nolint:errcheck // a diagnostic echo failing must not mask the real error
		_ = s.RunLogged(fmt.Sprintf("echo failed to configure puppet: %s", err))
		return err
	}

	return nil
}

// ConfigureMasterless writes puppet.conf for a node that compiles its own catalog with puppet apply:
// no server, and, as in ConfigureAgent, no environment, which each run passes.
func (s *Service) ConfigureMasterless() error {
	content := fmt.Sprintf("[main]\ncertname = %s\nreport = true\n", s.certName)

	return writeConfig(configPath, content)
}

// writeConfig writes puppet.conf, creating its directory first: the agent packages ship
// /etc/puppetlabs/puppet, but the openvox gem TurrisOS installs does not. It writes a temporary
// file and renames it into place, so puppet never reads half a file and the result has mode 0644
// whatever the umask or the mode of the file it replaces, such as the mode 1100 older installers
// gave puppet.conf.
func writeConfig(path, content string) (err error) {
	// nolint: mnd
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("could not create the directory for %s: %w", path, err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	defer func() {
		if err != nil {
			//nolint:errcheck // the write already failed; a leftover temporary file is the lesser problem
			_ = os.Remove(tmp.Name())
		}
	}()

	if _, err := tmp.WriteString(content); err != nil {
		//nolint:errcheck // the write error is the one worth returning
		_ = tmp.Close()
		return fmt.Errorf("could not write %s: %w", path, err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}

	// nolint: mnd
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return fmt.Errorf("could not set the mode of %s: %w", path, err)
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}

	return nil
}

// Check server status
func (s *Service) CheckServerStatus() error {
	// The openvox server value is a bare hostname; default to https when no
	// scheme is present.
	server := s.openvoxServer
	if parsed, err := url.Parse(server); err != nil || parsed.Scheme == "" {
		server = "https://" + server
	}

	statusURL := fmt.Sprintf("%s/status/v1/services", server)
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		// nolint: mnd
		Timeout: 5 * time.Second,
	}

	resp, err := client.Get(statusURL)
	if err != nil {
		//nolint:errcheck // a diagnostic echo failing must not mask the real error
		_ = s.RunLogged(fmt.Sprintf("echo Unable to reach Puppetserver: %s", err))
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("puppet server not reachable: %d", resp.StatusCode)
	}
	return nil
}

// Install agent from URL
func (s *Service) DownloadAgent(downloadPath, url string) error {
	resp, err := http.Get(url)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		//nolint:errcheck // a diagnostic echo failing must not mask the real error
		_ = s.RunLogged("echo openvox agent package not found at " + url)
		return fmt.Errorf("puppet agent download failed with status %d", resp.StatusCode)
	}

	f, err := os.Create(downloadPath)
	if err != nil {
		return fmt.Errorf("failed to create file: %w", err)
	}
	defer f.Close()

	if _, err := io.Copy(io.MultiWriter(f), resp.Body); err != nil {
		return fmt.Errorf("failed to save file: %w", err)
	}
	return nil
}

func (s *Service) FacterNewSetup() error {
	// Ensure facts.d directory exists
	if result := s.runner.Run("mkdir -p /etc/puppetlabs/facter/facts.d"); result.Err != nil {
		slog.Error("failed to create facts directory", slog.Any("error", result.Err))
	}

	currentTime := time.Now()
	facter := fmt.Sprintf(
		"---\ninstall_date: %d%02d%02d\n",
		currentTime.Year(),
		currentTime.Month(),
		currentTime.Day(),
	)

	// nolint: mnd
	err := os.WriteFile(constant.ExternalFacterFile, []byte(facter), 0o644)
	if err != nil {
		slog.Debug("failed to write external facter file",
			slog.String("file_path", constant.ExternalFacterFile),
			slog.Any("error", err),
		)
		errMsg := fmt.Sprintf("echo cannot create external facter file: %s", err.Error())
		//nolint:errcheck // a diagnostic echo failing must not mask the real error
		_ = s.RunLogged(errMsg)
		return fmt.Errorf("could not create %s: %w", constant.ExternalFacterFile, err)
	}

	slog.Debug("facter external setup file created", slog.String("path", constant.ExternalFacterFile))

	return nil
}
