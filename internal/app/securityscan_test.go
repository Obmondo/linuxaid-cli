package app

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/securityscan"
)

// scanLog keeps the order of what the workflow did across the API and the agent.
type scanLog struct{ steps []string }

func (l *scanLog) add(step string) { l.steps = append(l.steps, step) }

type fakeScanAPI struct {
	*scanLog
	goodCode    string
	pendingPoll int
	confirmErr  error
	statusErr   error
	down        bool
}

func (f *fakeScanAPI) Start(_ context.Context, email string, contactConsent bool) (securityscan.Started, error) {
	step := "start " + email
	if contactConsent {
		step += " contact"
	}
	f.add(step)

	return securityscan.Started{ID: "scan-1"}, nil
}

func (f *fakeScanAPI) Confirm(_ context.Context, id, code string) (securityscan.Enrollment, error) {
	f.add("confirm " + id + " " + code)
	if f.confirmErr != nil {
		return securityscan.Enrollment{}, f.confirmErr
	}
	if code != f.goodCode {
		return securityscan.Enrollment{}, refusal(http.StatusForbidden)
	}

	return securityscan.Enrollment{ServerName: "scan-ab", Group: "g", Token: "tok", Secret: "sec", DeadlineAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeScanAPI) Status(_ context.Context, id, secret string) (securityscan.Status, error) {
	f.add("status " + id + " " + secret)
	if f.down {
		return securityscan.Status{}, errors.New("no network")
	}
	if f.statusErr != nil {
		return securityscan.Status{}, f.statusErr
	}
	if f.pendingPoll > 0 {
		f.pendingPoll--

		return securityscan.Status{Status: "scanning"}, nil
	}

	return securityscan.Status{Status: "report_sent"}, nil
}

func (f *fakeScanAPI) Notify(_ context.Context, _, _, event string) error {
	f.add("notify " + event)
	if f.down {
		return errors.New("no network")
	}

	return nil
}

// refusal makes the error the real client returns for a status.
func refusal(statusCode int) error {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(statusCode) }))
	defer server.Close()
	_, err := securityscan.NewClient(server.URL).Status(context.Background(), "x", "x")

	return err
}

type fakeScanAgent struct {
	*scanLog
	installed   bool
	serverName  string
	downloadErr error
	setUpErr    error
	waitErr     error
	onWait      func()
	onSetUp     func()
}

func (f *fakeScanAgent) Installed() bool { return f.installed }

func (f *fakeScanAgent) Has(serverName string) bool { return f.installed && f.serverName == serverName }

func (f *fakeScanAgent) Download(context.Context, securityscan.Package, string) (string, error) {
	f.add("download")

	return "/tmp/agent.deb", f.downloadErr
}

func (f *fakeScanAgent) SetUp(_ context.Context, _ securityscan.Package, file, _ string, enrollment securityscan.Enrollment) error {
	f.add("set up " + file + " " + enrollment.ServerName)
	f.installed, f.serverName = true, enrollment.ServerName
	if f.onSetUp != nil {
		f.onSetUp()
	}

	return f.setUpErr
}

func (f *fakeScanAgent) WaitForScan(context.Context) error {
	f.add("wait")
	if f.onWait != nil {
		f.onWait()
	}

	return f.waitErr
}

func (f *fakeScanAgent) Stop() error {
	f.add("stop")

	return nil
}

func (f *fakeScanAgent) Remove() error {
	f.add("remove")
	f.installed = false

	return nil
}

type scanEnv struct {
	t     *testing.T
	log   *scanLog
	api   *fakeScanAPI
	agent *fakeScanAgent
	out   *strings.Builder
	scan  *SecurityScan
}

func newScanEnv(t *testing.T) *scanEnv {
	t.Helper()
	log, out := &scanLog{}, &strings.Builder{}
	env := &scanEnv{t: t, log: log, api: &fakeScanAPI{scanLog: log, goodCode: "123456"}, agent: &fakeScanAgent{scanLog: log}, out: out}
	env.scan = &SecurityScan{
		API: env.api, Agent: env.agent, Out: out, In: strings.NewReader(""),
		State:        securityscan.StateFile(filepath.Join(t.TempDir(), "scan.json")),
		Distribution: "ubuntu", Architecture: "amd64",
		pollInterval: time.Millisecond,
	}

	return env
}

func (e *scanEnv) answer(lines string) {
	e.scan.In, e.scan.lines = strings.NewReader(lines), nil
}

func (e *scanEnv) wantSteps(want ...string) {
	e.t.Helper()
	if got := strings.Join(e.log.steps, "\n"); got != strings.Join(want, "\n") {
		e.t.Errorf("steps:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func (e *scanEnv) wantOutput(parts ...string) {
	e.t.Helper()
	for _, part := range parts {
		if !strings.Contains(e.out.String(), part) {
			e.t.Errorf("the output misses %q:\n%s", part, e.out)
		}
	}
}

func TestSecurityScanFromQuestionToReport(t *testing.T) {
	env := newScanEnv(t)
	env.api.pendingPoll = 2
	env.answer("y\nadmin@example.com\nn\n000000\n 123456 \n")
	env.agent.onSetUp = func() {
		state, err := env.scan.State.Load()
		if err != nil || !state.AgentInstalled || state.Secret != "sec" {
			t.Errorf("the state has to be on disk before the agent is, so a crash can be cleaned up: %+v, %v", state, err)
		}
	}

	if err := env.scan.Run(t.Context(), SecurityScanInput{}); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 000000", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab",
		"wait", "notify scan_finished", "status scan-1 sec", "status scan-1 sec", "status scan-1 sec", "stop")
	env.wantOutput("installed packages", "stays installed", "few minutes", "admin@example.com", "linuxaid-cli security-scan cleanup")
}

func TestSecurityScanDoesNothingWithoutAYes(t *testing.T) {
	for _, answer := range []string{"n\n", "\n", ""} {
		env := newScanEnv(t)
		env.answer(answer)
		if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com"}); err == nil {
			t.Errorf("answer %q: want an error that says nothing was done", answer)
		}
		env.wantSteps()
	}
}

func TestSecurityScanWithoutATerminalTakesTwoRuns(t *testing.T) {
	env := newScanEnv(t)
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", ContactConsent: true, Yes: true}); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("download", "start admin@example.com contact")
	env.wantOutput("--code")

	env.log.steps = nil
	if err := env.scan.Run(t.Context(), SecurityScanInput{Code: "123456", Yes: true}); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("download", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab", "wait", "notify scan_finished", "status scan-1 sec", "stop")
}

func TestSecurityScanChecksTheAddressFirst(t *testing.T) {
	env := newScanEnv(t)
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin.example.com", Yes: true}); err == nil || !strings.Contains(err.Error(), "admin.example.com") {
		t.Errorf("unexpected error %v", err)
	}
	env.wantSteps()

	env.answer("y\nnobody\nadmin@example.com\nn\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{}); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("download", "start admin@example.com")
}

func TestSecurityScanCodeNeedsAStartedScan(t *testing.T) {
	env := newScanEnv(t)
	if err := env.scan.Run(t.Context(), SecurityScanInput{Code: "123456", Yes: true}); err == nil || !strings.Contains(err.Error(), "--email") {
		t.Errorf("unexpected error %v", err)
	}
	env.wantSteps()
}

func TestSecurityScanRefusesWhereItDoesNotBelong(t *testing.T) {
	for name, change := range map[string]func(*scanEnv){
		"wazuh is there":        func(e *scanEnv) { e.agent.installed = true },
		"managed by obmondo":    func(e *scanEnv) { e.scan.Managed = true },
		"unknown distribution":  func(e *scanEnv) { e.scan.Distribution = "alpine" },
		"scanned and not clean": func(e *scanEnv) { _ = e.scan.State.Save(securityscan.State{ScanID: "old", AgentInstalled: true}) },
	} {
		env := newScanEnv(t)
		change(env)
		if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err == nil {
			t.Errorf("%s: want an error", name)
		}
		env.wantSteps()
	}
}

func TestSecurityScanStopsAskingWhenTheCodeIsDead(t *testing.T) {
	env := newScanEnv(t)
	env.api.confirmErr = refusal(http.StatusGone)
	env.answer("123456\n123456\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err == nil {
		t.Error("want the refusal of the api")
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456")
	if _, err := env.scan.State.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a dead scan must not stand in the way of a new one, got %v", err)
	}
}

func TestSecurityScanKeepsTheCodeThroughAnOutage(t *testing.T) {
	for name, outage := range map[string]error{"no network": errors.New("no network"), "server error": refusal(http.StatusInternalServerError), "gateway": refusal(http.StatusBadGateway)} {
		env := newScanEnv(t)
		_ = env.scan.State.Save(securityscan.State{ScanID: "scan-1"})
		env.api.confirmErr = outage
		if err := env.scan.Run(t.Context(), SecurityScanInput{Code: "123456", Yes: true}); err == nil {
			t.Errorf("%s: want an error", name)
		}
		env.api.confirmErr = nil
		if err := env.scan.Run(t.Context(), SecurityScanInput{Code: "123456", Yes: true}); err != nil {
			t.Errorf("%s: the same code has to work afterwards, got %v", name, err)
		}
	}
}

func TestSecurityScanAsksAgainAfterAnOutage(t *testing.T) {
	env := newScanEnv(t)
	env.api.confirmErr = errors.New("no network")
	env.answer("123456\n123456\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err != nil {
		t.Errorf("unexpected error %v", err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456", "confirm scan-1 123456")
	env.wantOutput("no network", "--code")
}

func TestSecurityScanStopsTheAgentWithoutAReport(t *testing.T) {
	past := securityscan.State{ScanID: "scan-1", Secret: "sec", ServerName: "scan-ab", AgentInstalled: true, DeadlineAt: time.Now().Add(-2 * reportGrace)}
	for name, change := range map[string]func(*fakeScanAPI){
		"late report":  func(api *fakeScanAPI) { api.pendingPoll = 5 },
		"unknown scan": func(api *fakeScanAPI) { api.statusErr = refusal(http.StatusUnauthorized) },
	} {
		env := newScanEnv(t)
		_ = env.scan.State.Save(past)
		env.agent.installed, env.agent.serverName, env.agent.waitErr = true, "scan-ab", context.DeadlineExceeded
		change(env.api)
		if err := env.scan.Status(t.Context()); err == nil {
			t.Errorf("%s: want an error", name)
		}
		env.wantSteps("wait", "status scan-1 sec", "stop")
		env.wantOutput("security-scan cleanup")
	}
}

func TestSecurityScanLeavesAnotherWazuhAlone(t *testing.T) {
	env := newScanEnv(t)
	_ = env.scan.State.Save(securityscan.State{ScanID: "scan-1", Secret: "sec", ServerName: "scan-ab", AgentInstalled: true})
	env.agent.installed, env.agent.serverName = true, "their-own"
	if err := env.scan.Status(t.Context()); !errors.Is(err, securityscan.ErrAgentGone) {
		t.Errorf("unexpected error %v", err)
	}
	env.wantSteps()

	if err := env.scan.Cleanup(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("notify agent_removed")
	env.wantOutput("not the one the scan installed")
	if _, err := env.scan.State.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the scan must be forgotten, got %v", err)
	}
}

func TestSecurityScanUndoesAFailedInstall(t *testing.T) {
	env := newScanEnv(t)
	env.agent.setUpErr = errors.New("could not enroll")
	env.answer("123456\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err == nil || !strings.Contains(err.Error(), "could not enroll") {
		t.Errorf("unexpected error %v", err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab", "remove", "notify agent_removed")
	if _, err := env.scan.State.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("nothing is left to clean up, got %v", err)
	}
}

func TestSecurityScanMailsNobodyWhenTheDownloadFails(t *testing.T) {
	env := newScanEnv(t)
	env.agent.downloadErr = errors.New("no network")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err == nil {
		t.Error("want an error")
	}
	env.wantSteps("download")
}

func TestSecurityScanKeepsRunningWhenTheUserLeaves(t *testing.T) {
	env := newScanEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	env.agent.onWait, env.agent.waitErr = cancel, context.Canceled
	env.answer("123456\n")
	if err := env.scan.Run(ctx, SecurityScanInput{Email: "admin@example.com", Yes: true}); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab", "wait")
	env.wantOutput("linuxaid-cli security-scan status")

	env.log.steps, env.agent.waitErr, env.agent.onWait = nil, nil, nil
	if err := env.scan.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("wait", "notify scan_finished", "status scan-1 sec", "stop")
}

func TestSecurityScanEndsWhenTheAgentIsCleanedUp(t *testing.T) {
	env := newScanEnv(t)
	env.agent.waitErr = securityscan.ErrAgentGone
	env.answer("123456\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); !errors.Is(err, securityscan.ErrAgentGone) {
		t.Errorf("unexpected error %v", err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab", "wait")

	env = newScanEnv(t)
	env.agent.onWait = func() { env.agent.installed = false }
	env.answer("123456\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err != nil {
		t.Errorf("there is no agent left to stop, got %v", err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab", "wait",
		"notify scan_finished", "status scan-1 sec")
	env.wantOutput("The report is in your mail.")
}

func TestSecurityScanReportsAnUnfinishedScanAtTheDeadline(t *testing.T) {
	env := newScanEnv(t)
	env.agent.waitErr = context.DeadlineExceeded
	env.answer("123456\n")
	if err := env.scan.Run(t.Context(), SecurityScanInput{Email: "admin@example.com", Yes: true}); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("download", "start admin@example.com", "confirm scan-1 123456", "set up /tmp/agent.deb scan-ab", "wait", "status scan-1 sec", "stop")
}

func TestSecurityScanCleanup(t *testing.T) {
	installed := securityscan.State{ScanID: "scan-1", Secret: "sec", ServerName: "scan-ab", AgentInstalled: true}

	env := newScanEnv(t)
	env.agent.installed, env.agent.serverName = true, "scan-ab"
	if err := env.scan.Cleanup(t.Context(), true); err == nil {
		t.Error("a wazuh that the scan did not install must stay")
	}
	env.wantSteps()

	_ = env.scan.State.Save(installed)
	env.answer("n\n")
	if err := env.scan.Cleanup(t.Context(), false); err == nil {
		t.Error("want an error that says nothing was done")
	}
	env.wantSteps()

	env.answer("yes\n")
	if err := env.scan.Cleanup(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	env.wantSteps("remove", "notify agent_removed")
	if _, err := env.scan.State.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the state must be gone, got %v", err)
	}

	_ = env.scan.State.Save(installed)
	env.api.down = true
	if err := env.scan.Cleanup(t.Context(), true); err != nil {
		t.Errorf("the agent is removed, with or without the api: %v", err)
	}
}

func TestSecurityScanPromptEndsWithTheContext(t *testing.T) {
	env := newScanEnv(t)
	reader, writer := io.Pipe()
	defer writer.Close()
	env.scan.In = reader
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := env.scan.Run(ctx, SecurityScanInput{}); !errors.Is(err, context.Canceled) {
		t.Errorf("ctrl-c has to end a question, got %v", err)
	}
}
