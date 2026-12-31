package startclaudeshell_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// These tests run the real hook script against a local HTTP server standing
// in for the status sidecar. Payloads are synthetic; the shape mirrors a
// Claude Code 2.1.358 UserPromptSubmit payload.

type modeReports struct {
	mu     sync.Mutex
	bodies []map[string]string
	status int
}

func (m *modeReports) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		m.mu.Lock()
		m.bodies = append(m.bodies, body)
		status := m.status
		m.mu.Unlock()
		if status == 0 {
			status = 204
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (m *modeReports) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

func runModeHook(t *testing.T, url, state string, args []string, payload map[string]any) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	stdin, _ := json.Marshal(payload)
	cmd := exec.Command("/bin/bash", append([]string{filepath.Join(cwd, "permission-mode-check-hook.sh")}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "KYBER_PERMISSION_MODE_REPORT_URL=" + url, "KYBER_PERMISSION_MODE_STATE=" + state}
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("hook must exit 0 and print nothing: err=%v out=%q", err, out)
	}
}

func promptPayload(mode string) map[string]any {
	return map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s1", "permission_mode": mode, "prompt": "synthetic"}
}

// One report per pod and observed mode; a change of mode or of pod reports again.
func TestPermissionModeHookReportsOncePerPodAndMode(t *testing.T) {
	reports := &modeReports{}
	srv := reports.server(t)
	state := filepath.Join(t.TempDir(), "run", "reported")
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("default"))
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("default"))
	if reports.count() != 1 {
		t.Fatalf("same pod and mode reported %d times, want 1", reports.count())
	}
	if got := reports.bodies[0]; got["configured"] != "auto" || got["actual"] != "default" || got["podUID"] != "pod-1" {
		t.Fatalf("unexpected report: %v", got)
	}
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("auto"))
	runModeHook(t, srv.URL, state, []string{"auto", "pod-2"}, promptPayload("auto"))
	if reports.count() != 3 {
		t.Fatalf("mode change and pod change: %d reports, want 3", reports.count())
	}
}

// A report the sidecar did not take is sent again on the next prompt.
func TestPermissionModeHookRetriesAFailedReport(t *testing.T) {
	reports := &modeReports{status: 502}
	srv := reports.server(t)
	state := filepath.Join(t.TempDir(), "reported")
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("default"))
	reports.mu.Lock()
	reports.status = 204
	reports.mu.Unlock()
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("default"))
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("default"))
	if reports.count() != 2 {
		t.Fatalf("%d reports, want 2 (one refused, one accepted)", reports.count())
	}
}

// Anything that is not a usable prompt payload, or a registration without
// its arguments, sends nothing.
func TestPermissionModeHookIgnoresWhatItCannotUse(t *testing.T) {
	reports := &modeReports{}
	srv := reports.server(t)
	state := filepath.Join(t.TempDir(), "reported")
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, map[string]any{"hook_event_name": "Stop", "permission_mode": "default"})
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, map[string]any{"hook_event_name": "UserPromptSubmit"})
	runModeHook(t, srv.URL, state, []string{"auto", "pod-1"}, promptPayload("default; rm -rf /"))
	runModeHook(t, srv.URL, state, []string{"auto"}, promptPayload("default"))
	runModeHook(t, srv.URL, state, nil, promptPayload("default"))
	if reports.count() != 0 {
		t.Fatalf("unusable input was reported: %v", reports.bodies)
	}
}
