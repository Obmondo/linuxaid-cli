// Package securityscan runs a one time security scan of this server for someone without an Obmondo
// account: it talks to the public part of the Obmondo API and handles the Wazuh agent that scans.
package securityscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The events the API wants to hear about.
const (
	EventScanFinished = "scan_finished"
	EventAgentRemoved = "agent_removed"

	statusReportSent = "report_sent"
	apiTimeout       = 30 * time.Second
	maxAnswerBytes   = 1 << 20
)

// Client calls the security scan part of the Obmondo API. Unlike the other API clients it needs no
// puppet certificate, since the server it runs on is not known to Obmondo.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

// NewClient returns a Client for the API at baseURL, such as https://api.obmondo.com/api.
func NewClient(baseURL string) *Client {
	return &Client{baseURL: strings.TrimRight(baseURL, "/") + "/v1/security-scans", httpClient: &http.Client{Timeout: apiTimeout}}
}

// Started is a scan that waits for the code from the mail.
type Started struct {
	ID            string    `json:"id"`
	CodeExpiresAt time.Time `json:"code_expires_at"`
}

// Enrollment is what the Wazuh agent enrolls with, and the secret for later calls about the scan.
type Enrollment struct {
	ServerName string    `json:"server_name"`
	Group      string    `json:"group"`
	Token      string    `json:"token"`
	Secret     string    `json:"secret"`
	DeadlineAt time.Time `json:"deadline_at"`
}

// Status is how far a scan is.
type Status struct {
	Status string `json:"status"`
}

// ReportSent reports whether the mail with the results is out.
func (s Status) ReportSent() bool {
	return s.Status == statusReportSent
}

// Start asks for a scan; the API mails a code to the address.
func (c *Client) Start(ctx context.Context, email string, contactConsent bool) (Started, error) {
	var started Started
	err := c.call(ctx, http.MethodPost, "", "", map[string]any{"email": email, "contact_consent": contactConsent}, &started)

	return started, err
}

// Confirm trades the code from the mail for the enrollment.
func (c *Client) Confirm(ctx context.Context, id, code string) (Enrollment, error) {
	var enrollment Enrollment
	err := c.call(ctx, http.MethodPost, "/"+url.PathEscape(id)+"/confirm", "", map[string]any{"code": code}, &enrollment)

	return enrollment, err
}

// Status asks how far the scan is.
func (c *Client) Status(ctx context.Context, id, secret string) (Status, error) {
	var status Status
	err := c.call(ctx, http.MethodGet, "/"+url.PathEscape(id), secret, nil, &status)

	return status, err
}

// Notify tells the API what happened on this server.
func (c *Client) Notify(ctx context.Context, id, secret, event string) error {
	return c.call(ctx, http.MethodPut, "/"+url.PathEscape(id)+"/events/"+url.PathEscape(event), secret, nil, nil)
}

// RefusedError is an answer of the API that is not a success.
type RefusedError struct {
	StatusCode int
	reason     string
	resolution string
}

func (e *RefusedError) Error() string {
	switch {
	case e.reason == "":
		return fmt.Sprintf("the obmondo api answered with status %d", e.StatusCode)
	case e.resolution == "":
		return e.reason
	default:
		return e.reason + ": " + e.resolution
	}
}

// IsStatus reports whether err is an answer of the API with this http status.
func IsStatus(err error, statusCode int) bool {
	var refused *RefusedError

	return errors.As(err, &refused) && refused.StatusCode == statusCode
}

func (c *Client) call(ctx context.Context, method, path, secret string, input map[string]any, data any) error {
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if secret != "" {
		request.Header.Set("Authorization", "Bearer "+secret)
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("could not reach the obmondo api: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
	if err != nil {
		return fmt.Errorf("could not read the answer of the obmondo api: %w", err)
	}

	answer := struct {
		Data       any    `json:"data"`
		ErrorText  string `json:"error_text"`
		Resolution string `json:"resolution"`
	}{Data: data}
	decodeErr := json.Unmarshal(raw, &answer)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return &RefusedError{StatusCode: response.StatusCode, reason: answer.ErrorText, resolution: answer.Resolution}
	}
	if decodeErr != nil {
		return fmt.Errorf("could not read the answer of the obmondo api: %w", decodeErr)
	}

	return nil
}
