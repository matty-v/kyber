package api

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"testing"

	utilexec "k8s.io/client-go/util/exec"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// POST …/key: the fixtures and the script fake are those of
// routes_session_input_test.go.

const keyPath = "/api/v1/agents/alpha/key"

// The list the route accepts, spelled out: a change to sessionKeys must be a
// change here, in kyber-session-input's KEYS and in the console's type.
func TestSessionKeysAllowList(t *testing.T) {
	want := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "down", "enter", "escape", "n", "space", "tab", "up", "y"}
	var got []string
	for key := range sessionKeys {
		got = append(got, key)
	}
	sort.Strings(got)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("sessionKeys = %v\nwant          %v", got, want)
	}
}

// Every key on the list reaches the script as its name, alone, on stdin.
func TestAgentKeySendsExactlyTheNamedKey(t *testing.T) {
	for key := range sessionKeys {
		t.Run(key, func(t *testing.T) {
			script := &fakeInputExec{stdout: "sent\n"}
			s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))
			rr := inputRequest(h, "logs-key", http.MethodPost, keyPath, `{"key":"`+key+`"}`)
			if rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
				t.Fatalf("%d %s", rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("the response is cacheable")
			}
			if script.count() != 1 {
				t.Fatalf("script runs = %d, want 1", script.count())
			}
			call := script.calls[0]
			if call.pod != "agent-alpha" || call.mode != sessionInputKey || call.runtime != "claude-code" || call.stdin != key || !call.deadline {
				t.Fatalf("script call = %+v", call)
			}
			if got := answerOutcome(s); got != "success" {
				t.Fatalf("audit outcome = %q, want success", got)
			}
		})
	}
}

// Anything but one key from the list is refused before the script: the
// route never carries text.
func TestAgentKeyBodyValidation(t *testing.T) {
	for name, body := range map[string]string{
		"empty":                ``,
		"not JSON":             `enter`,
		"no key":               `{}`,
		"null key":             `{"key":null}`,
		"key not a string":     `{"key":1}`,
		"a list of keys":       `{"key":["down","enter"]}`,
		"empty key":            `{"key":""}`,
		"a key not listed":     `{"key":"q"}`,
		"zero":                 `{"key":"0"}`,
		"two digits":           `{"key":"12"}`,
		"upper case":           `{"key":"Enter"}`,
		"tmux's own name":      `{"key":"Escape"}`,
		"another tmux key":     `{"key":"C-c"}`,
		"a tmux flag":          `{"key":"-l"}`,
		"padded":               `{"key":" enter "}`,
		"a trailing newline":   `{"key":"enter\n"}`,
		"two names":            `{"key":"down enter"}`,
		"text":                 `{"key":"yes, and don't ask again"}`,
		"a message's body":     `{"text":"hello"}`,
		"text beside a key":    `{"key":"enter","text":"hello"}`,
		"unknown field":        `{"key":"enter","runtime":"codex"}`,
		"trailing content":     `{"key":"enter"} {"key":"enter"}`,
		"body too large":       `{"key":"` + strings.Repeat("y", 4<<10) + `"}`,
		"a key under the size": `{"key":"` + strings.Repeat("y", 100) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			script := &fakeInputExec{stdout: inputSent}
			_, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))
			rr := inputRequest(h, subagentTestKey, http.MethodPost, keyPath, body)
			if rr.Code != http.StatusBadRequest || errorCode(t, rr.Body.Bytes()) != "bad_request" {
				t.Fatalf("%d %s", rr.Code, rr.Body.String())
			}
			if script.count() != 0 {
				t.Fatal("the script ran for a body that is not a key")
			}
		})
	}
}

// The script's token decides the status, as for a message.
func TestAgentKeyResults(t *testing.T) {
	missing := "runuser: failed to execute /usr/local/bin/kyber-session-input: No such file or directory\n"
	for _, tc := range []struct {
		name, stdout, stderr string
		err                  error
		want                 int
		code                 string
		outcome              string
	}{
		{"sent", "sent\n", "", nil, 204, "", "success"},
		{"sent, stream error after the token", "sent\n", "", errors.New("stream reset"), 204, "", "success"},
		{"busy", "busy\n", "", nil, 409, "busy", "unknown"},
		{"session restarting", "session_restart_in_progress\n", "", nil, 409, "session_restart_in_progress", "unknown"},
		{"no session", "agent_session_absent\n", "", nil, 409, "agent_session_absent", "unknown"},
		{"script says unsupported", "unsupported\n", "", nil, 422, "unsupported", "unknown"},
		{"failed (also: a script that predates the key action)", "failed\n", "", nil, 500, "failed", "unknown"},
		{"dialog_open is not a key result", "dialog_open\n", "", nil, 500, "failed", "unknown"},
		{"an interrupt's token is not a result", "interrupted\n", "", nil, 500, "failed", "unknown"},
		{"not_working is not a key result", "not_working\n", "", nil, 500, "failed", "unknown"},
		{"unknown token", "pressed\n", "", nil, 500, "failed", "unknown"},
		{"no output", "", "", nil, 500, "failed", "unknown"},
		{"script missing (exit 127)", "", "", utilexec.CodeExitError{Err: errors.New("exit"), Code: 127}, 501, "runtime_image_too_old", "unknown"},
		{"script missing (launcher message)", "", missing, utilexec.CodeExitError{Err: errors.New("exit"), Code: 1}, 501, "runtime_image_too_old", "unknown"},
		{"exec broke", "", "", errors.New("stream reset"), 500, "failed", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := &fakeInputExec{stdout: tc.stdout, stderr: tc.stderr, err: tc.err}
			s, h := inputServer(t, script, subagentAgent("alpha", "codex"))
			rr := inputRequest(h, "logs-key", http.MethodPost, keyPath, `{"key":"escape"}`)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.want == http.StatusNoContent {
				if rr.Body.Len() != 0 {
					t.Fatalf("a 204 with a body: %s", rr.Body.String())
				}
			} else if got := errorCode(t, rr.Body.Bytes()); got != tc.code {
				t.Fatalf("code %q, want %q", got, tc.code)
			}
			if script.count() != 1 {
				t.Fatalf("script runs = %d, want 1", script.count())
			}
			if call := script.calls[0]; call.mode != sessionInputKey || call.runtime != "codex" || call.stdin != "escape" {
				t.Fatalf("script call = %+v", call)
			}
			if got := answerOutcome(s); got != tc.outcome {
				t.Fatalf("audit outcome = %q, want %q", got, tc.outcome)
			}
		})
	}
}

// Refusals decided before the script: nothing is exec'd.
func TestAgentKeyRefusedBeforeTheScript(t *testing.T) {
	for _, tc := range []struct {
		name, agent string
		want        int
		code        string
	}{
		{"agent not running", "stopped", http.StatusConflict, "agent_not_running"},
		{"unsupported runtime", "hermes", http.StatusUnprocessableEntity, "unsupported"},
		{"unsupported runtime, stopped", "hermes-stopped", http.StatusUnprocessableEntity, "unsupported"},
		{"unknown runtime", "future", http.StatusUnprocessableEntity, "unsupported"},
		{"unknown agent", "nobody", http.StatusNotFound, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := &fakeInputExec{stdout: inputSent}
			_, h := inputServer(t, script, stoppedAgent("stopped", "claude-code"), subagentAgent("hermes", "hermes"), stoppedAgent("hermes-stopped", "hermes"), subagentAgent("future", "some-future-harness"))
			rr := inputRequest(h, subagentTestKey, http.MethodPost, "/api/v1/agents/"+tc.agent+"/key", `{"key":"enter"}`)
			if rr.Code != tc.want || errorCode(t, rr.Body.Bytes()) != tc.code {
				t.Fatalf("%d %s", rr.Code, rr.Body.String())
			}
			if script.count() != 0 {
				t.Fatal("the script ran")
			}
		})
	}
	t.Run("no exec configured", func(t *testing.T) {
		_, h := inputServer(t, nil, subagentAgent("alpha", "claude-code"))
		rr := inputRequest(h, subagentTestKey, http.MethodPost, keyPath, `{"key":"enter"}`)
		if rr.Code != http.StatusServiceUnavailable || errorCode(t, rr.Body.Bytes()) != "service_unavailable" {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
	})
}

// The route follows the runtime declaration: enumerating the registry keeps
// a future runtime from being typed into by accident.
func TestAgentKeyFollowsTheRuntimeDeclaration(t *testing.T) {
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	declared := 0
	for _, d := range descriptors {
		t.Run(d.ID, func(t *testing.T) {
			script := &fakeInputExec{stdout: inputSent}
			_, h := inputServer(t, script, subagentAgent("alpha", d.ID))
			rr := inputRequest(h, subagentTestKey, http.MethodPost, keyPath, `{"key":"enter"}`)
			if d.Supports(runtimes.SessionKeys) {
				declared++
				if rr.Code != http.StatusNoContent || script.count() != 1 || script.calls[0].runtime != d.ID {
					t.Fatalf("%d %s (runs %d)", rr.Code, rr.Body.String(), script.count())
				}
				return
			}
			if rr.Code != http.StatusUnprocessableEntity || script.count() != 0 {
				t.Fatalf("%d %s (runs %d)", rr.Code, rr.Body.String(), script.count())
			}
		})
	}
	if declared == 0 {
		t.Fatal("no registered runtime declares session-keys")
	}
}

func TestAgentKeyPermissions(t *testing.T) {
	other := "/api/v1/agents/beta/key"
	for _, tc := range []struct {
		name, key, method, path string
		want                    int
		wantRuns                int
	}{
		{"no credential", "", "POST", keyPath, http.StatusUnauthorized, 0},
		{"only transcripts:read", "reader-key", "POST", keyPath, http.StatusForbidden, 0},
		{"lifecycle:write without agents:exec", "lifecycle-key", "POST", keyPath, http.StatusForbidden, 0},
		{"agents:exec on another Agent", "logs-key", "POST", other, http.StatusForbidden, 0},
		{"agents:exec on this Agent", "logs-key", "POST", keyPath, http.StatusNoContent, 1},
		{"administrator", subagentTestKey, "POST", keyPath, http.StatusNoContent, 1},
		{"administrator on another Agent", subagentTestKey, "POST", other, http.StatusNoContent, 1},
		{"agents:exec cannot GET it", "logs-key", "GET", keyPath, http.StatusForbidden, 0},
		{"agents:exec cannot PUT it", "logs-key", "PUT", keyPath, http.StatusForbidden, 0},
		{"administrator GET is not allowed", subagentTestKey, "GET", keyPath, http.StatusMethodNotAllowed, 0},
		{"agents:exec on a longer path", "logs-key", "POST", keyPath + "/enter", http.StatusForbidden, 0},
		{"agents:exec with a trailing slash", "logs-key", "POST", keyPath + "/", http.StatusForbidden, 0},
		{"administrator on a longer path", subagentTestKey, "POST", keyPath + "/enter", http.StatusNotFound, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := &fakeInputExec{stdout: inputSent}
			s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"), subagentAgent("beta", "codex"))
			rr := inputRequest(h, tc.key, tc.method, tc.path, `{"key":"enter"}`)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if script.count() != tc.wantRuns {
				t.Fatalf("script runs = %d, want %d", script.count(), tc.wantRuns)
			}
			if tc.want == http.StatusForbidden && tc.method == http.MethodPost && strings.HasSuffix(tc.path, "/key") {
				// The denial is recorded as what it was: a refused agents:exec.
				denied := false
				for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
					if rec.Event.Action == string(ScopeAgentExec) && rec.Event.ResourceKind == "agent" && rec.Event.Outcome == "deny" {
						denied = true
					}
				}
				if !denied {
					t.Fatalf("the denial is not audited as agents:exec: %+v", s.SecurityAudit.(*testutil.SecurityAudit).Records())
				}
			}
		})
	}
}

// The key's name is on stdin, never in the argv; the mode is.
func TestSessionInputKeyArgv(t *testing.T) {
	want := "nsenter --target 1 --mount --uts --ipc --net --pid --root --wd -- runuser -u kyber -- /usr/local/bin/kyber-session-input key claude-code"
	if got := strings.Join(sessionInputArgv(sessionInputKey, "claude-code"), " "); got != want {
		t.Fatalf("argv = %s\nwant   %s", got, want)
	}
}

// What is recorded about a key: its name in the server log (it is one of a
// fixed list, not the operator's words), and the agents:exec admission and
// outcome in the audit trail. A refused body is never logged or echoed, and
// what the script prints besides its token goes nowhere.
func TestAgentKeyRecordsOnlyTheKeyName(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	script := &fakeInputExec{stdout: "sent\n", stderr: "screen: " + screenCanary}
	s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))
	if rr := inputRequest(h, "logs-key", http.MethodPost, keyPath, `{"key":"down"}`); rr.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	refused := inputRequest(h, "logs-key", http.MethodPost, keyPath, `{"key":"`+messageCanary+`"}`)
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", refused.Code, refused.Body.String())
	}
	script.mu.Lock()
	script.stdout = "screen: " + screenCanary
	script.mu.Unlock()
	broken := inputRequest(h, "logs-key", http.MethodPost, keyPath, `{"key":"enter"}`)
	if broken.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", broken.Code, broken.Body.String())
	}

	for _, part := range []string{`"msg":"session input"`, `"agent":"alpha"`, `"mode":"key"`, `"key":"down"`, `"result":"sent"`, `"key":"enter"`, `"stderr_bytes":`} {
		if !strings.Contains(logs.String(), part) {
			t.Fatalf("the log lacks %s: %s", part, logs.String())
		}
	}
	for where, content := range map[string]string{"the server log": logs.String(), "a refusal": refused.Body.String(), "a failure": broken.Body.String()} {
		if strings.Contains(content, messageCanary) || strings.Contains(content, screenCanary) {
			t.Fatalf("a refused body or screen text in %s: %s", where, content)
		}
	}
	seen := 0
	for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
		if rec.Event.Action == string(ScopeAgentExec) && rec.Event.ResourceKind == "agent" && rec.Event.ResourceName == "alpha" {
			seen++
		}
	}
	if seen == 0 {
		t.Fatal("no agents:exec record for the key")
	}
}
