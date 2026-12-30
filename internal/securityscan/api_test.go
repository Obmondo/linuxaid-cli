package securityscan

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type recordedRequest struct {
	method, path, authorization string
	body                        map[string]any
}

// fakeAPI answers every request with the given status and body and keeps what it was asked.
func fakeAPI(t *testing.T, status int, body string) (*Client, *[]recordedRequest) {
	t.Helper()
	requests := &[]recordedRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen := recordedRequest{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization")}
		_ = json.NewDecoder(r.Body).Decode(&seen.body)
		*requests = append(*requests, seen)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	return NewClient(server.URL + "/api/"), requests
}

func TestClientStartsAndConfirmsAScan(t *testing.T) {
	client, requests := fakeAPI(t, http.StatusCreated, `{"success":true,"data":{"id":"scan-id","code_expires_at":"2026-01-02T03:04:05Z"}}`)
	started, err := client.Start(t.Context(), "admin@example.com", true)
	if err != nil || started.ID != "scan-id" {
		t.Fatalf("Start() = %+v, %v", started, err)
	}
	got := (*requests)[0]
	if got.method != http.MethodPost || got.path != "/api/v1/security-scans" || got.body["email"] != "admin@example.com" || got.body["contact_consent"] != true {
		t.Errorf("unexpected request %+v", got)
	}

	client, requests = fakeAPI(t, http.StatusOK, `{"success":true,"data":{"server_name":"scan-ab","group":"security-scan","token":"tok","secret":"sec","deadline_at":"2026-01-02T04:04:05Z"}}`)
	enrollment, err := client.Confirm(t.Context(), "scan-id", "012345")
	if err != nil {
		t.Fatal(err)
	}
	want := Enrollment{ServerName: "scan-ab", Group: "security-scan", Token: "tok", Secret: "sec", DeadlineAt: time.Date(2026, 1, 2, 4, 4, 5, 0, time.UTC)}
	if enrollment != want {
		t.Errorf("Confirm() = %+v, want %+v", enrollment, want)
	}
	if got := (*requests)[0]; got.path != "/api/v1/security-scans/scan-id/confirm" || got.body["code"] != "012345" {
		t.Errorf("unexpected request %+v", got)
	}
}

func TestClientSendsTheScanSecretOnLaterCalls(t *testing.T) {
	client, requests := fakeAPI(t, http.StatusOK, `{"success":true,"data":{"status":"report_sent"}}`)
	status, err := client.Status(t.Context(), "scan-id", "sec")
	if err != nil || !status.ReportSent() {
		t.Fatalf("Status() = %+v, %v", status, err)
	}
	if err := client.Notify(t.Context(), "scan-id", "sec", EventAgentRemoved); err != nil {
		t.Fatal(err)
	}

	for i, want := range []recordedRequest{
		{method: http.MethodGet, path: "/api/v1/security-scans/scan-id", authorization: "Bearer sec"},
		{method: http.MethodPut, path: "/api/v1/security-scans/scan-id/events/agent_removed", authorization: "Bearer sec"},
	} {
		got := (*requests)[i]
		if got.method != want.method || got.path != want.path || got.authorization != want.authorization {
			t.Errorf("request %d = %+v, want %+v", i, got, want)
		}
	}
}

func TestClientExplainsARefusal(t *testing.T) {
	client, _ := fakeAPI(t, http.StatusForbidden, `{"success":false,"error_text":"the code is wrong","resolution":"check the code in the mail and try again"}`)
	_, err := client.Confirm(t.Context(), "scan-id", "012345")
	if err == nil || err.Error() != "the code is wrong: check the code in the mail and try again" {
		t.Errorf("unexpected error %v", err)
	}
	if !IsStatus(err, http.StatusForbidden) || IsStatus(err, http.StatusGone) {
		t.Error("the status of a refusal must stay readable")
	}

	client, _ = fakeAPI(t, http.StatusBadGateway, `<html>bad gateway</html>`)
	if _, err := client.Start(t.Context(), "admin@example.com", false); err == nil || !IsStatus(err, http.StatusBadGateway) {
		t.Errorf("an answer that is not from the api must be an error, got %v", err)
	}
}
