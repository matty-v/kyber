package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/matty-v/kyber/pkg/permissiondenials"
	"github.com/matty-v/kyber/pkg/subagents"
)

// These tests reuse the subagent route fixtures (routes_subagents_test.go):
// the endpoint runs on the same machinery.

// denialCanary is in every part of the sample a control plane could leak.
const denialCanary = "CANARY-d41c"

const sampleDenialsDoc = `{"denials":[` +
	`{"at":"2026-12-30T19:12:52.000Z","kind":"approval","toolName":"Write","toolInput":"{\"file_path\":\"/synthetic ` + denialCanary + `\"}","reason":"Needed an approval ` + denialCanary + `"},` +
	`{"at":"2026-12-30T19:12:50.000Z","kind":"classifier","toolName":"Bash","toolInput":"{\"command\":\"synthetic\"}","reason":""}],"more":true}`

func TestPermissionDenialsHappyPath(t *testing.T) {
	exec := &fakeSubagentExec{stdout: sampleDenialsDoc}
	_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))

	rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/permission-denials")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Error("the refused actions are cacheable")
	}
	var body struct {
		Supported  bool   `json:"supported"`
		ObservedAt string `json:"observedAt"`
		permissiondenials.Document
	}
	if err := strictDecode(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding %s: %v", rr.Body.String(), err)
	}
	if !body.Supported || body.ObservedAt == "" || len(body.Denials) != 2 || !body.More ||
		body.Denials[0].Kind != permissiondenials.KindApproval || body.Denials[1].ToolName != "Bash" {
		t.Fatalf("body = %s", rr.Body.String())
	}

	// One exec, in the read-only tailer container, with the fixed argv and
	// the reader on stdin. Nothing in it comes from the caller.
	if exec.count() != 1 {
		t.Fatalf("execs = %d", exec.count())
	}
	call := exec.calls[0]
	if call.pod != "agent-alpha" || call.container != subagents.ContainerName || !reflect.DeepEqual(call.argv, permissiondenials.Argv()) ||
		call.stdin != permissiondenials.Script || !call.deadline {
		t.Fatalf("unexpected exec: pod=%s container=%s argv=%v deadline=%v", call.pod, call.container, call.argv, call.deadline)
	}
}

func TestPermissionDenialsRuntimeGatingAndPodState(t *testing.T) {
	exec := &fakeSubagentExec{stdout: sampleDenialsDoc}
	_, h := subagentServer(t, exec, subagentAgent("codex", "codex"), subagentPod("codex", "uid-1"), subagentAgent("idle", "claude-code"))

	// A runtime with no reviewed mode is a normal answer, and is not read.
	rr := subagentGet(h, subagentTestKey, "/api/v1/agents/codex/permission-denials")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"supported":false`) {
		t.Fatalf("got %d %s", rr.Code, rr.Body.String())
	}
	rr = subagentGet(h, subagentTestKey, "/api/v1/agents/idle/permission-denials")
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), `"code":"agent_not_running"`) {
		t.Fatalf("got %d %s", rr.Code, rr.Body.String())
	}
	rr = subagentGet(h, subagentTestKey, "/api/v1/agents/nobody/permission-denials")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("got %d %s", rr.Code, rr.Body.String())
	}
	if exec.count() != 0 {
		t.Fatal("a pod was read for an agent that cannot report refusals")
	}
}

func TestPermissionDenialsPermissionParityWithTranscripts(t *testing.T) {
	for _, tc := range []struct {
		name, key, method, path string
		want                    int
	}{
		{"no credential", "", "GET", "/api/v1/agents/alpha/permission-denials", http.StatusUnauthorized},
		{"transcripts:read on the Agent", "reader-key", "GET", "/api/v1/agents/alpha/permission-denials", http.StatusOK},
		{"transcripts:read on another Agent", "reader-key", "GET", "/api/v1/agents/beta/permission-denials", http.StatusForbidden},
		{"logs and exec do not grant it", "logs-key", "GET", "/api/v1/agents/alpha/permission-denials", http.StatusForbidden},
		{"a subpath is not delegated", "reader-key", "GET", "/api/v1/agents/alpha/permission-denials/other", http.StatusForbidden},
		{"a write is not delegated", "reader-key", "POST", "/api/v1/agents/alpha/permission-denials", http.StatusForbidden},
		{"administrator", subagentTestKey, "GET", "/api/v1/agents/alpha/permission-denials", http.StatusOK},
		{"administrator cannot write through it", subagentTestKey, "POST", "/api/v1/agents/alpha/permission-denials", http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{stdout: sampleDenialsDoc}
			_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"), subagentAgent("beta", "claude-code"), subagentPod("beta", "uid-2"))
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.key != "" {
				req.Header.Set("Authorization", "Bearer "+tc.key)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.want != http.StatusOK && exec.count() != 0 {
				t.Fatal("the pod was read for a request that was not allowed")
			}
			if strings.Contains(rr.Body.String(), denialCanary) != (tc.want == http.StatusOK) {
				t.Fatalf("refused-action text in a %d body: %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestPermissionDenialsErrorMappingKeepsTextOutOfBodyAndLog(t *testing.T) {
	private := "PRIVATE " + denialCanary
	for _, tc := range []struct {
		name     string
		stdout   string
		stderr   string
		err      error
		want     int
		wantCode string
	}{
		{"reader internal", `{"error":"internal"}`, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"an error code the reader does not have", `{"error":"` + private + `"}`, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"garbage", "Traceback: " + private, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"empty output", "", "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"unknown field", `{"denials":[],"more":false,"secret":"` + private + `"}`, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"trailing data", `{"denials":[],"more":false}{"denials":[]}`, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"no list", `{"more":false}`, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"an unknown kind", strings.Replace(sampleDenialsDoc, `"kind":"approval"`, `"kind":"other"`, 1), "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"an over-long input", `{"denials":[{"at":"2026-12-30T19:12:52.000Z","kind":"classifier","toolName":"Bash","toolInput":"` + strings.Repeat("x", permissiondenials.MaxInputRunes+1) + `","reason":""}],"more":false}`, "", nil, http.StatusBadGateway, "permission_denials_read_failed"},
		{"exec failed with stderr", "", "python3: " + private, errors.New("command terminated with exit code 1"), http.StatusBadGateway, "permission_denials_read_failed"},
		{"exec timed out", "", "", context.DeadlineExceeded, http.StatusGatewayTimeout, "permission_denials_read_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(previous)

			exec := &fakeSubagentExec{stdout: tc.stdout, stderr: tc.stderr, err: tc.err}
			_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/permission-denials")
			if rr.Code != tc.want || !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("got %d %s, want %d %s", rr.Code, rr.Body.String(), tc.want, tc.wantCode)
			}
			if strings.Contains(rr.Body.String(), denialCanary) {
				t.Fatal("reader output or stderr reached the caller")
			}
			if strings.Contains(logs.String(), denialCanary) {
				t.Fatalf("reader output or stderr reached the server log: %s", logs.String())
			}
		})
	}
}

// A successful read leaves the refused actions out of the server log too.
func TestPermissionDenialsTextStaysOutOfTheLog(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	exec := &fakeSubagentExec{stdout: sampleDenialsDoc}
	_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/permission-denials"); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(logs.String(), denialCanary) {
		t.Fatalf("refused-action text in the server log: %s", logs.String())
	}
}
