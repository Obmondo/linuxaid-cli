package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"

	"gitea.obmondo.com/EnableIT/linuxaid-cli/internal/securityscan"
)

const (
	reportPollInterval = 15 * time.Second
	// reportGrace is how long after the deadline of a scan its report can still be on its way.
	reportGrace  = 10 * time.Minute
	notifyWithin = 30 * time.Second

	scanExplanation = `This scans the server once for known vulnerabilities and weak configuration.

  - It installs the Wazuh agent %s, which runs as root.
  - The agent sends Obmondo the host name, the operating system, the list of
    installed packages and the results of the configuration checks. It reads no
    logs and changes no settings.
  - Obmondo stores these results and your email address, and mails you a report.
  - Afterwards the agent is stopped. It stays installed until you run
    "linuxaid-cli security-scan cleanup".

`
	scanGoesOn = `
The scan goes on without this command, and the report comes by mail. The agent
keeps running until you run one of these:

  linuxaid-cli security-scan status    wait for the report, then stop the agent
  linuxaid-cli security-scan cleanup   remove the agent
`
)

var (
	errScanDeclined = errors.New("nothing was done")
	errNoScan       = errors.New("no security scan was run on this server")
	errNoAnswer     = errors.New("no answer")
)

type scanAPI interface {
	Start(ctx context.Context, email string, contactConsent bool) (securityscan.Started, error)
	Confirm(ctx context.Context, id, code string) (securityscan.Enrollment, error)
	Status(ctx context.Context, id, secret string) (securityscan.Status, error)
	Notify(ctx context.Context, id, secret, event string) error
}

type scanAgent interface {
	Installed() bool
	Has(serverName string) bool
	Download(ctx context.Context, pkg securityscan.Package, dir string) (string, error)
	SetUp(ctx context.Context, pkg securityscan.Package, file, dir string, enrollment securityscan.Enrollment) error
	WaitForScan(ctx context.Context) error
	Stop() error
	Remove() error
}

// SecurityScan is the one time security scan of a server whose owner has no Obmondo account.
type SecurityScan struct {
	API   scanAPI
	Agent scanAgent
	State securityscan.StateFile
	In    io.Reader
	Out   io.Writer
	// Distribution and DistributionLike are the ID and ID_LIKE of os-release.
	Distribution     string
	DistributionLike string
	Architecture     string
	// Managed is true on servers Obmondo already looks after, which get Wazuh from LinuxAid.
	Managed bool

	pollInterval time.Duration
	lines        chan string
}

// SecurityScanInput is what the user can say up front instead of being asked.
type SecurityScanInput struct {
	Email          string
	Code           string
	ContactConsent bool
	Yes            bool
}

// Run scans the server and returns once the report is mailed. When nobody is there to type the code,
// it returns after asking for one, and a second run with the code goes on from there.
func (s *SecurityScan) Run(ctx context.Context, input SecurityScanInput) error {
	pkg, state, err := s.check(input)
	if err != nil {
		return err
	}
	if !input.Yes {
		s.printf(scanExplanation, securityscan.AgentVersion)
		if err := s.agree(ctx, "Scan this server?"); err != nil {
			return err
		}
	}
	if input.Code == "" {
		if input, err = s.askContact(ctx, input); err != nil {
			return err
		}
	}

	dir, err := os.MkdirTemp("", "linuxaid-security-scan-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a leftover package in the temp directory does no harm
	s.printf("Downloading the Wazuh agent.\n")
	file, err := s.Agent.Download(ctx, pkg, dir)
	if err != nil {
		return err
	}

	if input.Code == "" {
		started, err := s.API.Start(ctx, input.Email, input.ContactConsent)
		if err != nil {
			return err
		}
		state = securityscan.State{ScanID: started.ID}
		if err := s.State.Save(state); err != nil {
			return err
		}
		s.printf("We sent a code to %s. It is valid for 10 minutes.\n", input.Email)
	}
	enrollment, err := s.confirm(ctx, state.ScanID, input.Code)
	if errors.Is(err, errNoAnswer) {
		s.printf("Run this with the code from the mail to go on:\n\n  linuxaid-cli security-scan --yes --code <code>\n")
		return nil
	}
	if err != nil {
		return err
	}

	state.Secret, state.ServerName, state.DeadlineAt, state.AgentInstalled = enrollment.Secret, enrollment.ServerName, enrollment.DeadlineAt, true
	if err := s.State.Save(state); err != nil {
		return err
	}
	s.printf("Installing the Wazuh agent.\n")
	if err := s.Agent.SetUp(ctx, pkg, file, dir, enrollment); err != nil {
		return errors.Join(err, s.remove(ctx, state))
	}

	return s.finish(ctx, state)
}

// check refuses a scan before anything is asked, sent or installed.
func (s *SecurityScan) check(input SecurityScanInput) (securityscan.Package, securityscan.State, error) {
	pkg, err := securityscan.PackageFor(s.Distribution, s.DistributionLike, s.Architecture)
	if err != nil {
		return pkg, securityscan.State{}, err
	}
	state, err := s.State.Load()
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return pkg, state, err
	case state.AgentInstalled:
		return pkg, state, errors.New(`this server was scanned before: run "linuxaid-cli security-scan cleanup" first`)
	case s.Managed:
		return pkg, state, errors.New("this server is managed with LinuxAid already: its security results are in the Obmondo portal")
	case s.Agent.Installed():
		return pkg, state, errors.New("this server has Wazuh installed already, and the scan would change its setup")
	case input.Code != "" && state.ScanID == "":
		return pkg, state, errors.New("no scan waits for a code: start one with --email")
	}

	return pkg, state, nil
}

func (s *SecurityScan) askContact(ctx context.Context, input SecurityScanInput) (SecurityScanInput, error) {
	if input.Email != "" {
		if !isEmail(input.Email) {
			return input, fmt.Errorf("%q is not an email address", input.Email)
		}
		return input, nil
	}
	for !isEmail(input.Email) {
		email, err := s.ask(ctx, "Email address for the report: ")
		if err != nil {
			return input, fmt.Errorf("say where the report goes with --email: %w", err)
		}
		input.Email = email
	}
	if !input.ContactConsent && !input.Yes {
		answer, err := s.ask(ctx, "May Obmondo contact you about the results? [y/N] ")
		if err != nil {
			return input, err
		}
		input.ContactConsent = isYes(answer)
	}

	return input, nil
}

// confirm asks for the code until it is right, or uses the one it is given.
func (s *SecurityScan) confirm(ctx context.Context, id, code string) (securityscan.Enrollment, error) {
	given := code != ""
	for {
		if !given {
			var err error
			if code, err = s.ask(ctx, "Code from the mail: "); err != nil {
				return securityscan.Enrollment{}, err
			}
		}
		enrollment, err := s.API.Confirm(ctx, id, code)
		if err == nil {
			return enrollment, nil
		}
		if securityscan.IsStatus(err, http.StatusNotFound) || securityscan.IsStatus(err, http.StatusConflict) || securityscan.IsStatus(err, http.StatusGone) {
			return enrollment, errors.Join(err, s.State.Delete())
		}
		if given || ctx.Err() != nil {
			return enrollment, err
		}
		s.printf("%s\n", err)
	}
}

// finish waits for the scan and its report, then stops the agent. It returns early, without an
// error, when the user leaves: the scan does not need this command.
func (s *SecurityScan) finish(ctx context.Context, state securityscan.State) error {
	s.printf("Scanning. This takes up to an hour, most often a few minutes.\n")
	scanCtx, cancel := context.WithDeadline(ctx, state.DeadlineAt)
	defer cancel()
	err := s.Agent.WaitForScan(scanCtx)
	if err == nil {
		err = s.API.Notify(ctx, state.ScanID, state.Secret, securityscan.EventScanFinished)
	}
	if ctx.Err() != nil {
		s.printf(scanGoesOn)
		return nil
	}
	if errors.Is(err, securityscan.ErrAgentGone) {
		return err
	}
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		s.printf("The report waits for the end of the hour: %s\n", err)
	}

	s.printf("Waiting for the report. It is made a few minutes after the scan.\n")
	sent, err := s.waitForReport(ctx, state)
	if err == nil && !sent {
		s.printf(scanGoesOn)
		return nil
	}
	if sent {
		s.printf("The report is in your mail.\n")
	}

	return errors.Join(err, s.stopAgent(state))
}

func (s *SecurityScan) stopAgent(state securityscan.State) error {
	if !s.Agent.Has(state.ServerName) {
		return nil
	}
	if err := s.Agent.Stop(); err != nil {
		return err
	}
	s.printf("The Wazuh agent is stopped but still installed. To remove it:\n\n  linuxaid-cli security-scan cleanup\n")

	return nil
}

func (s *SecurityScan) waitForReport(ctx context.Context, state securityscan.State) (bool, error) {
	interval := s.pollInterval
	if interval == 0 {
		interval = reportPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		status, err := s.API.Status(ctx, state.ScanID, state.Secret)
		if err == nil && status.ReportSent() {
			return true, nil
		}
		if securityscan.IsStatus(err, http.StatusUnauthorized) {
			return false, err
		}
		if time.Now().After(state.DeadlineAt.Add(reportGrace)) {
			return false, errors.Join(errors.New("the report did not go out in time"), err)
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-ticker.C:
		}
	}
}

// Status picks up a scan whose first command ended early.
func (s *SecurityScan) Status(ctx context.Context) error {
	state, err := s.installedScan()
	if err != nil {
		return err
	}
	if !s.Agent.Has(state.ServerName) {
		return securityscan.ErrAgentGone
	}

	return s.finish(ctx, state)
}

// Cleanup removes the agent that the scan installed. The results stay with Obmondo. A Wazuh that
// somebody installed since then is left alone.
func (s *SecurityScan) Cleanup(ctx context.Context, yes bool) error {
	state, err := s.installedScan()
	if err != nil {
		return err
	}
	if s.Agent.Installed() && !s.Agent.Has(state.ServerName) {
		s.printf("The Wazuh on this server is not the one the scan installed, so it stays.\n")
		return s.forget(ctx, state)
	}
	if !yes {
		if err := s.agree(ctx, "Remove the Wazuh agent and all its files from this server?"); err != nil {
			return err
		}
	}
	if err := s.remove(ctx, state); err != nil {
		return err
	}
	s.printf("The Wazuh agent is removed.\n")

	return nil
}

func (s *SecurityScan) installedScan() (securityscan.State, error) {
	state, err := s.State.Load()
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !state.AgentInstalled) {
		return state, errNoScan
	}

	return state, err
}

func (s *SecurityScan) remove(ctx context.Context, state securityscan.State) error {
	if err := s.Agent.Remove(); err != nil {
		return err
	}

	return s.forget(ctx, state)
}

// forget works after the user pressed ctrl-c too, and does not need the API: telling it is a courtesy.
func (s *SecurityScan) forget(ctx context.Context, state securityscan.State) error {
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyWithin)
	defer cancel()
	if err := s.API.Notify(notifyCtx, state.ScanID, state.Secret, securityscan.EventAgentRemoved); err != nil {
		s.printf("Could not tell Obmondo that the agent is gone: %s\n", err)
	}

	return s.State.Delete()
}

func (s *SecurityScan) agree(ctx context.Context, question string) error {
	answer, err := s.ask(ctx, question+" [y/N] ")
	if errors.Is(err, errNoAnswer) {
		return fmt.Errorf("%w: say yes with --yes", errScanDeclined)
	}
	if err != nil {
		return err
	}
	if !isYes(answer) {
		return errScanDeclined
	}

	return nil
}

// ask returns one line from the user, or errNoAnswer when there is nobody to type one.
func (s *SecurityScan) ask(ctx context.Context, question string) (string, error) {
	if s.lines == nil {
		s.lines = make(chan string)
		go func(in io.Reader, lines chan<- string) {
			defer close(lines)
			for scanner := bufio.NewScanner(in); scanner.Scan(); {
				lines <- strings.TrimSpace(scanner.Text())
			}
		}(s.In, s.lines)
	}

	s.printf("%s", question)
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line, ok := <-s.lines:
		if !ok {
			s.printf("\n")
			return "", errNoAnswer
		}
		return line, nil
	}
}

func isEmail(text string) bool {
	address, err := mail.ParseAddress(text)

	return err == nil && address.Address == text
}

func isYes(answer string) bool {
	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes")
}

func (s *SecurityScan) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.Out, format, args...)
}
