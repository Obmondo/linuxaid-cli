package securityscan

import (
	"cmp"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
)

const (
	agentHome            = "/var/ossec"
	agentConfig          = agentHome + "/etc/ossec.conf"
	agentInternalOptions = agentHome + "/etc/local_internal_options.conf"
	agentLog             = agentHome + "/logs/ossec.log"
	// agentOldLogs is where the agent moves its log at midnight.
	agentOldLogs        = agentHome + "/logs/wazuh/*/*/ossec-*.log"
	agentAuthCommand    = agentHome + "/bin/wazuh-agent-auth --token-file "
	agentControlCommand = agentHome + "/bin/wazuh-control "
	systemdRuntimeDir   = "/run/systemd/system"

	// logPackagesSent is written after the manager took the package list, which is also when it
	// looks for vulnerabilities. logChecksSent is the same for the configuration checks.
	logPackagesSent = "VD first sync completed"
	logChecksSent   = "SCA synchronization finished successfully"

	downloadTimeout = 5 * time.Minute
	maxPackageBytes = 100 << 20
	logPollInterval = 5 * time.Second
	// enrollFor is how long an enrollment is tried. The nodes of a Wazuh cluster get a new token some
	// seconds after the node that made it.
	enrollFor       = 2 * time.Minute
	agentConfigMode = 0o640
	tokenFileMode   = 0o600
	tokenFileName   = "token"
	// exitRefused is how wazuh-agent-auth ends when the manager refused the enrollment.
	exitRefused = 4
	// maxCommandOutput is how much of what a failed command said ends up in the error.
	maxCommandOutput = 500
	// agentOptions keep the manager from changing the agent's setup, and its old logs readable.
	agentOptions = "agent.remote_conf=0\nmonitord.compress=0\n"
)

// ErrAgentGone means the agent that the scan set up was removed or replaced.
var ErrAgentGone = errors.New("the wazuh agent of the scan is not on this server any more")

var (
	errChecksum  = errors.New("the wazuh agent package does not match its published checksum")
	errPlainName = errors.New("the api answered with a name that is not plain text")

	plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

// Agent handles the Wazuh agent on this server.
type Agent struct {
	runner       shell.Runner
	root         string
	pollInterval time.Duration
	enrollFor    time.Duration
	httpClient   *http.Client
}

// NewAgent returns the Agent of this server.
func NewAgent(runner shell.Runner) *Agent {
	return &Agent{runner: runner, root: "/", pollInterval: logPollInterval, enrollFor: enrollFor, httpClient: &http.Client{Timeout: downloadTimeout}}
}

func (a *Agent) path(name string) string {
	return filepath.Join(a.root, name)
}

func (a *Agent) exists(name string) bool {
	_, err := os.Lstat(a.path(name))

	return err == nil
}

// Installed reports whether any Wazuh, agent or manager, is on this server.
func (a *Agent) Installed() bool {
	return a.exists(agentHome) || a.exists("/etc/ossec-init.conf") || a.exists("/var/wazuh-manager")
}

// Has reports whether the Wazuh agent on this server is the one that was set up for the scan.
func (a *Agent) Has(serverName string) bool {
	raw, err := os.ReadFile(a.path(agentConfig))

	return err == nil && serverName != "" && strings.Contains(string(raw), "<agent_name>"+serverName+"</agent_name>")
}

// Download fetches the package into dir and checks it against the built in checksum.
func (a *Agent) Download(ctx context.Context, pkg Package, dir string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pkg.url, nil)
	if err != nil {
		return "", err
	}
	response, err := a.httpClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("could not download the wazuh agent: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("could not download the wazuh agent: %s answered with status %d", request.URL.Host, response.StatusCode)
	}

	name := filepath.Join(dir, path.Base(pkg.url))
	file, err := os.Create(name)
	if err != nil {
		return "", err
	}
	sum := sha512.New()
	_, err = io.Copy(io.MultiWriter(file, sum), io.LimitReader(response.Body, maxPackageBytes))
	err = errors.Join(err, file.Close())
	if err == nil && hex.EncodeToString(sum.Sum(nil)) != pkg.sha512 {
		err = errChecksum
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(name))
	}

	return name, nil
}

// SetUp installs the downloaded package, limits the agent to the scan, enrolls it and starts it. dir
// holds the enrollment token for as long as the enrollment takes.
func (a *Agent) SetUp(ctx context.Context, pkg Package, file, dir string, enrollment Enrollment) error {
	if !plainName.MatchString(enrollment.ServerName) || !plainName.MatchString(enrollment.Group) {
		return errPlainName
	}
	install := "dpkg -i "
	if pkg.kind == kindRPM {
		install = "rpm -i "
	}
	if err := a.run("install the wazuh agent", install+file); err != nil {
		return err
	}
	if err := a.configure(enrollment); err != nil {
		return fmt.Errorf("could not configure the wazuh agent: %w", err)
	}

	tokenFile := filepath.Join(dir, tokenFileName)
	if err := os.WriteFile(tokenFile, []byte(enrollment.Token), tokenFileMode); err != nil {
		return err
	}
	enrollErr := a.enroll(ctx, agentAuthCommand+tokenFile)
	if err := errors.Join(enrollErr, os.Remove(tokenFile)); err != nil {
		return err
	}

	return a.service("start")
}

// enroll tries again while the manager refuses, see enrollFor.
func (a *Agent) enroll(ctx context.Context, command string) error {
	giveUp := time.After(a.enrollFor)
	for {
		result := a.runner.Capture(command)
		if result.Succeeded() {
			return nil
		}
		err := failure("enroll the wazuh agent", command, result)
		if result.ExitCode != exitRefused || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-giveUp:
			return err
		case <-time.After(a.pollInterval):
		}
	}
}

// configure writes over the files of the package, which keeps their owner.
func (a *Agent) configure(enrollment Enrollment) error {
	config := strings.NewReplacer("{{server_name}}", enrollment.ServerName, "{{group}}", enrollment.Group).Replace(scanConfig)

	return errors.Join(
		os.WriteFile(a.path(agentConfig), []byte(config), agentConfigMode),
		os.WriteFile(a.path(agentInternalOptions), []byte(agentOptions), agentConfigMode),
	)
}

// Stop stops the agent. It stays installed and enrolled.
func (a *Agent) Stop() error {
	return a.service("stop")
}

func (a *Agent) service(action string) error {
	command := agentControlCommand + action
	if a.exists(systemdRuntimeDir) {
		command = "systemctl " + action + " wazuh-agent"
	}

	return a.run(action+" the wazuh agent", command)
}

// WaitForScan returns once the agent has sent its packages and its configuration checks.
func (a *Agent) WaitForScan(ctx context.Context) error {
	ticker := time.NewTicker(a.pollInterval)
	defer ticker.Stop()
	for {
		if !a.Installed() {
			return ErrAgentGone
		}
		log, err := a.readLogs()
		if err != nil {
			return err
		}
		if strings.Contains(log, logPackagesSent) && strings.Contains(log, logChecksSent) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (a *Agent) readLogs() (string, error) {
	files, err := filepath.Glob(a.path(agentOldLogs))
	if err != nil {
		return "", err
	}
	var logs []byte
	for _, file := range append(files, a.path(agentLog)) {
		raw, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		logs = append(logs, raw...)
	}

	return string(logs), nil
}

// Remove takes the agent and everything it wrote off this server.
func (a *Agent) Remove() error {
	remove := ""
	switch {
	case a.runner.Quiet("dpkg-query -W wazuh-agent").Succeeded():
		remove = "dpkg --purge wazuh-agent"
	case a.runner.Quiet("rpm -q wazuh-agent").Succeeded():
		remove = "rpm -e wazuh-agent"
	}
	if remove != "" {
		if err := a.run("remove the wazuh agent", remove); err != nil {
			return err
		}
	}

	return os.RemoveAll(a.path(agentHome))
}

func (a *Agent) run(what, command string) error {
	if result := a.runner.Capture(command); !result.Succeeded() {
		return failure(what, command, result)
	}

	return nil
}

// failure says what the failed command said last.
func failure(what, command string, result shell.Result) error {
	said := strings.Join(strings.Fields(result.Output), " ")
	if len(said) > maxCommandOutput {
		said = said[len(said)-maxCommandOutput:]
	}

	return fmt.Errorf("could not %s: %q ended with status %d: %s", what, command, result.ExitCode, cmp.Or(said, fmt.Sprint(result.Err)))
}
