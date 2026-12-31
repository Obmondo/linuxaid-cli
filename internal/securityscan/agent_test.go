package securityscan

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell"
	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/shell/shelltest"
)

func testAgent(t *testing.T) (*Agent, *shelltest.Recorder, string) {
	t.Helper()
	runner := &shelltest.Recorder{Results: map[string]shell.Result{}}
	root := t.TempDir()

	return &Agent{runner: runner, root: root, pollInterval: time.Millisecond, enrollFor: 20 * time.Millisecond, httpClient: http.DefaultClient}, runner, root
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPackageForPicksTheOfficialPackage(t *testing.T) {
	for _, tt := range []struct{ id, like, arch, want string }{
		{"ubuntu", "debian", "amd64", "apt/pool/main/w/wazuh-agent/wazuh-agent_5.0.0_amd64.deb"},
		{"debian", "", "arm64", "apt/pool/main/w/wazuh-agent/wazuh-agent_5.0.0_arm64.deb"},
		{"rhel", "fedora", "amd64", "yum/wazuh-agent-5.0.0.x86_64.rpm"},
		{"almalinux", "rhel centos fedora", "arm64", "yum/wazuh-agent-5.0.0.aarch64.rpm"},
		{"sles", "suse", "amd64", "yum/wazuh-agent-5.0.0.x86_64.rpm"},
		{"ol", "fedora", "amd64", "yum/wazuh-agent-5.0.0.x86_64.rpm"},
	} {
		pkg, err := PackageFor(tt.id, tt.like, tt.arch)
		if err != nil || !strings.HasSuffix(pkg.url, "/"+tt.want) || len(pkg.sha512) != sha512.Size*2 {
			t.Errorf("PackageFor(%s, %s) = %+v, %v", tt.id, tt.arch, pkg, err)
		}
	}
	for _, tt := range [][3]string{{"alpine", "", "amd64"}, {"turrisos", "lede openwrt", "arm"}, {"ubuntu", "debian", "arm"}} {
		if _, err := PackageFor(tt[0], tt[1], tt[2]); err == nil {
			t.Errorf("PackageFor(%v) must be refused", tt)
		}
	}
}

func TestDownloadKeepsOnlyThePublishedPackage(t *testing.T) {
	agent, _, _ := testAgent(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("package")) }))
	defer server.Close()
	sum := sha512.Sum512([]byte("package"))
	dir := t.TempDir()

	path, err := agent.Download(t.Context(), Package{url: server.URL + "/agent.deb", sha512: hex.EncodeToString(sum[:])}, dir)
	if err != nil || path != filepath.Join(dir, "agent.deb") {
		t.Fatalf("Download() = %q, %v", path, err)
	}

	if _, err := agent.Download(t.Context(), Package{url: server.URL + "/other.deb", sha512: strings.Repeat("0", 128)}, dir); !errors.Is(err, errChecksum) {
		t.Errorf("a changed package must be refused, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other.deb")); !os.IsNotExist(err) {
		t.Error("a refused package must not stay on disk")
	}
}

func TestInstalledFindsAnyWazuh(t *testing.T) {
	for _, path := range []string{"var/ossec/etc/ossec.conf", "etc/ossec-init.conf", "var/wazuh-manager/VERSION"} {
		agent, _, root := testAgent(t)
		if agent.Installed() {
			t.Error("an empty server has no wazuh")
		}
		writeFile(t, filepath.Join(root, path), "x")
		if !agent.Installed() {
			t.Errorf("%s must count as an installed wazuh", path)
		}
	}
}

func TestSetUpConfiguresTheAgentBeforeItEnrolls(t *testing.T) {
	agent, runner, root := testAgent(t)
	writeFile(t, filepath.Join(root, agentConfig), "<ossec_config>default</ossec_config>")
	writeFile(t, filepath.Join(root, agentInternalOptions), "")
	dir := t.TempDir()

	pkg := Package{kind: kindDeb}
	if err := agent.SetUp(t.Context(), pkg, "/tmp/agent.deb", dir, Enrollment{ServerName: "scan-ab12", Group: "security-scan", Token: "tok"}); err != nil {
		t.Fatal(err)
	}

	tokenFile := filepath.Join(dir, "token")
	want := []string{
		"dpkg -i /tmp/agent.deb",
		"/var/ossec/bin/wazuh-agent-auth --token-file " + tokenFile,
		"/var/ossec/bin/wazuh-control start",
	}
	if got := runner.Commands(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands = %q, want %q", got, want)
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Error("the token must not stay on disk")
	}

	raw, err := os.ReadFile(filepath.Join(root, agentConfig))
	if err != nil {
		t.Fatal(err)
	}
	config := string(raw)
	for _, part := range []string{
		"<agent_name>scan-ab12</agent_name>", "<groups>security-scan</groups>",
		"<rootcheck><disabled>yes</disabled></rootcheck>", "<syscheck><disabled>yes</disabled></syscheck>",
		"<active-response><disabled>yes</disabled></active-response>", "<agent-upgrade><enabled>no</enabled></agent-upgrade>",
		"<packages>yes</packages>", "<processes>no</processes>", "<users>no</users>", "<network>no</network>",
	} {
		if !strings.Contains(config, part) {
			t.Errorf("the agent config misses %s", part)
		}
	}
	if got := strings.Count(config, "<synchronization><interval>30s</interval></synchronization>"); got != 2 {
		t.Errorf("the packages and the checks must both be sent again soon after a refusal, got %d of 2", got)
	}
	if strings.Contains(config, "localfile") {
		t.Error("the agent must not read logs")
	}
	if raw, _ := os.ReadFile(filepath.Join(root, agentInternalOptions)); string(raw) != "agent.remote_conf=0\nmonitord.compress=0\n" {
		t.Errorf("the agent must not take settings from the manager, and must keep its old log readable, got %q", raw)
	}

	for name, want := range map[string]bool{"scan-ab12": true, "scan-ab1": false, "scan-other": false, "": false} {
		if got := agent.Has(name); got != want {
			t.Errorf("Has(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSetUpRefusesNamesThatAreNotPlain(t *testing.T) {
	agent, runner, _ := testAgent(t)
	for _, enrollment := range []Enrollment{
		{ServerName: "a</agent_name>", Group: "security-scan"},
		{ServerName: "scan-ab", Group: "x y"},
		{ServerName: "", Group: "security-scan"},
	} {
		if err := agent.SetUp(t.Context(), Package{kind: kindDeb}, "/tmp/agent.deb", t.TempDir(), enrollment); err == nil {
			t.Errorf("SetUp(%+v) must be refused", enrollment)
		}
	}
	if len(runner.Commands()) != 0 {
		t.Error("nothing may be installed for a refused name")
	}
}

func TestSetUpStopsAtTheFirstFailure(t *testing.T) {
	agent, runner, root := testAgent(t)
	writeFile(t, filepath.Join(root, agentConfig), "x")
	dir := t.TempDir()
	runner.Results["/var/ossec/bin/wazuh-agent-auth --token-file "+filepath.Join(dir, "token")] = shell.Result{ExitCode: 4, Err: errors.New("exit status 4")}

	err := agent.SetUp(t.Context(), Package{kind: kindRPM}, "/tmp/agent.rpm", dir, Enrollment{ServerName: "scan-ab", Group: "security-scan", Token: "tok"})
	if err == nil || !strings.Contains(err.Error(), "enroll") {
		t.Errorf("unexpected error %v", err)
	}
	if !runner.Ran("rpm -i /tmp/agent.rpm") || runner.Ran("wazuh-control start") {
		t.Errorf("unexpected commands %q", runner.Commands())
	}
	if _, err := os.Stat(filepath.Join(dir, "token")); !os.IsNotExist(err) {
		t.Error("the token must not stay on disk after a failure")
	}
}

// refusing refuses the first enrollments, as a Wazuh cluster does until the token reached every node.
type refusing struct {
	*shelltest.Recorder

	refusals, tries int
	onTry           func()
}

func (r *refusing) Capture(command string) shell.Result {
	result := r.Recorder.Capture(command)
	if !strings.HasPrefix(command, agentAuthCommand) {
		return result
	}
	r.tries++
	if r.onTry != nil {
		r.onTry()
	}
	if r.tries <= r.refusals {
		return shell.Result{ExitCode: 4, Err: errors.New("exit status 4"), Output: "The manager does not know this token."}
	}

	return result
}

func TestSetUpEnrollsOnceTheTokenReachedEveryNode(t *testing.T) {
	agent, recorder, root := testAgent(t)
	writeFile(t, filepath.Join(root, agentConfig), "x")
	dir := t.TempDir()
	runner := &refusing{Recorder: recorder, refusals: 2, onTry: func() {
		if _, err := os.Stat(filepath.Join(dir, "token")); err != nil {
			t.Errorf("every try needs the token: %v", err)
		}
	}}
	agent.runner = runner

	if err := agent.SetUp(t.Context(), Package{kind: kindDeb}, "/tmp/agent.deb", dir, Enrollment{ServerName: "scan-ab", Group: "security-scan", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if runner.tries != 3 || !recorder.Ran("wazuh-control start") {
		t.Errorf("want three tries and a start, got %d tries and %q", runner.tries, recorder.Commands())
	}
	if _, err := os.Stat(filepath.Join(dir, "token")); !os.IsNotExist(err) {
		t.Error("the token must not stay on disk")
	}
}

func TestSetUpStopsTryingToEnroll(t *testing.T) {
	enrollment := Enrollment{ServerName: "scan-ab", Group: "security-scan", Token: "tok"}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, test := range map[string]struct {
		ctx       context.Context
		enrollFor time.Duration
		exitCode  int
		most      int
	}{
		"after a while":               {ctx: t.Context(), enrollFor: 20 * time.Millisecond, exitCode: 4, most: 25},
		"when the user stops it":      {ctx: cancelled, enrollFor: time.Hour, exitCode: 4, most: 1},
		"when trying again is no use": {ctx: t.Context(), enrollFor: time.Hour, exitCode: 3, most: 1},
	} {
		t.Run(name, func(t *testing.T) {
			agent, runner, root := testAgent(t)
			writeFile(t, filepath.Join(root, agentConfig), "x")
			agent.enrollFor = test.enrollFor
			dir := t.TempDir()
			runner.Results[agentAuthCommand+filepath.Join(dir, "token")] = shell.Result{ExitCode: test.exitCode, Err: errors.New("failed")}

			if err := agent.SetUp(test.ctx, Package{kind: kindDeb}, "/tmp/agent.deb", dir, enrollment); err == nil || !strings.Contains(err.Error(), "enroll") {
				t.Errorf("unexpected error %v", err)
			}
			tries := 0
			for _, command := range runner.Commands() {
				if strings.HasPrefix(command, agentAuthCommand) {
					tries++
				}
			}
			if tries < 1 || tries > test.most || runner.Ran("wazuh-control start") {
				t.Errorf("got %d tries, commands %q", tries, runner.Commands())
			}
		})
	}
}

func TestSetUpSaysWhatThePackageToolSaid(t *testing.T) {
	agent, runner, _ := testAgent(t)
	runner.Results["rpm -i /tmp/agent.rpm"] = shell.Result{
		ExitCode: 1, Err: errors.New("exit status 1"),
		Output: strings.Repeat("x", 2*maxCommandOutput) + "\nerror: Failed dependencies:\n\tprocps is needed by wazuh-agent-5.0.0-1\n",
	}
	err := agent.SetUp(t.Context(), Package{kind: kindRPM}, "/tmp/agent.rpm", t.TempDir(), Enrollment{ServerName: "scan-ab", Group: "security-scan", Token: "tok"})
	if err == nil || !strings.HasSuffix(err.Error(), "error: Failed dependencies: procps is needed by wazuh-agent-5.0.0-1") {
		t.Fatalf("the user has to learn what is missing, got %v", err)
	}
	if len(err.Error()) > 2*maxCommandOutput {
		t.Errorf("the message is too long: %d characters", len(err.Error()))
	}
}

func TestStartAndStopUseSystemdWhereItRuns(t *testing.T) {
	agent, runner, root := testAgent(t)
	if err := agent.Stop(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "run/systemd/system/x"), "")
	if err := agent.Stop(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(runner.Commands(), "\n"); got != "/var/ossec/bin/wazuh-control stop\nsystemctl stop wazuh-agent" {
		t.Errorf("unexpected commands %q", got)
	}
}

func TestWaitForScanNeedsBothParts(t *testing.T) {
	const packages, checks = "x INFO: VD first sync completed, metadata marker persisted.\n", "x INFO: SCA synchronization finished successfully.\n"
	agent, _, root := testAgent(t)
	log := filepath.Join(root, agentLog)

	goneCtx, cancelGone := context.WithTimeout(t.Context(), time.Second)
	defer cancelGone()
	if err := agent.WaitForScan(goneCtx); !errors.Is(err, ErrAgentGone) {
		t.Errorf("without an agent there is nothing to wait for, got %v", err)
	}
	writeFile(t, filepath.Join(root, agentConfig), "x")

	for name, content := range map[string]string{"no log": "", "only packages": packages, "only checks": checks} {
		if content != "" {
			writeFile(t, log, content)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if err := agent.WaitForScan(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: the scan is not finished, got %v", name, err)
		}
		cancel()
	}

	writeFile(t, log, checks+"other line\n"+packages)
	if err := agent.WaitForScan(t.Context()); err != nil {
		t.Errorf("the scan is finished, got %v", err)
	}

	// The agent moves its log away at midnight.
	writeFile(t, filepath.Join(root, "var/ossec/logs/wazuh/2026/Dec/ossec-30.log"), checks)
	writeFile(t, log, packages)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := agent.WaitForScan(ctx); err != nil {
		t.Errorf("a scan that runs past midnight is finished too, got %v", err)
	}
}

func TestRemoveLeavesNothingBehind(t *testing.T) {
	for _, tt := range []struct{ installed, notInstalled, remove string }{
		{"dpkg-query -W wazuh-agent", "rpm -q wazuh-agent", "dpkg --purge wazuh-agent"},
		{"rpm -q wazuh-agent", "dpkg-query -W wazuh-agent", "rpm -e wazuh-agent"},
	} {
		agent, runner, root := testAgent(t)
		runner.Results[tt.notInstalled] = shell.Result{ExitCode: 1, Err: errors.New("exit status 1")}
		writeFile(t, filepath.Join(root, "var/ossec/etc/client.keys"), "x")
		if err := agent.Remove(); err != nil {
			t.Fatal(err)
		}
		if !runner.Ran(tt.remove) {
			t.Errorf("want %q, got %q", tt.remove, runner.Commands())
		}
		if agent.Installed() {
			t.Error("the agent's files must be gone")
		}
	}
}

func TestRemoveKeepsTheFilesWhenThePackageStays(t *testing.T) {
	agent, runner, root := testAgent(t)
	runner.Results["dpkg --purge wazuh-agent"] = shell.Result{ExitCode: 2, Err: errors.New("exit status 2")}
	writeFile(t, filepath.Join(root, "var/ossec/etc/client.keys"), "x")
	if err := agent.Remove(); err == nil {
		t.Error("a failed removal must be reported")
	}
	if !agent.Installed() {
		t.Error("files of a package that is still installed must stay")
	}
}
