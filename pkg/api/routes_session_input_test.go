package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	utilexec "k8s.io/client-go/util/exec"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/matty-v/kyber/internal/testutil"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// These tests reuse the subagent fixtures (routes_subagents_test.go) for the
// Agents, pods and keys; the in-pod script is faked through
// Server.SessionInputExec.

const (
	messagePath   = "/api/v1/agents/alpha/message"
	interruptPath = "/api/v1/agents/alpha/interrupt"
)

// messageCanary is the operator's message in the leak test; screenCanary
// stands for what the agent's screen shows. Finding either anywhere but the
// script's stdin is a leak.
const (
	messageCanary = "MESSAGE-CANARY-7be2"
	screenCanary  = "SCREEN-CANARY-40af"
)

// fakeInputExec is the in-pod script.
type fakeInputExec struct {
	mu     sync.Mutex
	calls  []inputExecCall
	stdout string
	stderr string
	err    error
	// gate, when set, holds each run until it is closed. started receives
	// once a run is waiting on it.
	gate    chan struct{}
	started chan struct{}
}

type inputExecCall struct {
	pod, mode, runtime, stdin string
	deadline                  bool
	ctxErr                    error
}

func (f *fakeInputExec) exec(ctx context.Context, pod, mode, runtimeID string, stdin io.Reader) ([]byte, []byte, error) {
	body, _ := io.ReadAll(stdin)
	if f.gate != nil {
		if f.started != nil {
			f.started <- struct{}{}
		}
		select {
		case <-f.gate:
		case <-ctx.Done():
		}
	}
	_, hasDeadline := ctx.Deadline()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, inputExecCall{pod: pod, mode: mode, runtime: runtimeID, stdin: string(body), deadline: hasDeadline, ctxErr: ctx.Err()})
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return []byte(f.stdout), []byte(f.stderr), f.err
}

func (f *fakeInputExec) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// inputServer is the subagent fixture's Server with the script fake and a
// key that holds lifecycle:write (and transcripts:read) but not agents:exec.
// "logs-key" holds agents:exec on alpha only; "reader-key" transcripts:read.
func inputServer(t *testing.T, script *fakeInputExec, objs ...client.Object) (*Server, http.Handler) {
	t.Helper()
	// A second Server over the fixture's objects: the first BuildHandler is
	// what registers a Server's keys.
	base, _ := subagentServer(t, nil, objs...)
	s := &Server{
		SecurityAudit: testutil.NewSecurityAudit(),
		APIKey:        base.APIKey,
		Namespace:     base.Namespace,
		K8sClient:     base.K8sClient,
		Callers: append(append([]ScopedCaller(nil), base.Callers...),
			ScopedCaller{Name: "lifecycle", Key: "lifecycle-key", PrincipalID: "principal_lifecycle", TenantID: "tenant_fixture", CredentialID: "credential_lifecycle", CredentialGeneration: 1, Scopes: []string{"lifecycle:write", "transcripts:read"}, AgentResources: []string{"kyber-system/alpha"}}),
	}
	if script != nil {
		s.SessionInputExec = script.exec
	}
	return s, s.BuildHandler()
}

func inputRequest(h http.Handler, key, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func stoppedAgent(name, runtimeID string) *kyberv1.Agent {
	a := subagentAgent(name, runtimeID)
	a.Status.Phase = kyberv1.AgentPhaseStopped
	return a
}

func TestAgentMessageBodyValidation(t *testing.T) {
	for name, body := range map[string]string{
		"empty":                      ``,
		"not JSON":                   `hello`,
		"no text":                    `{}`,
		"null text":                  `{"text":null}`,
		"text not string":            `{"text":7}`,
		"blank text":                 `{"text":" \n\t "}`,
		"only controls":              `{"text":"\u001b\u0000"}`,
		"unknown field":              `{"text":"hello","runtime":"codex"}`,
		"trailing content":           `{"text":"hello"} {"text":"again"}`,
		"over 4000 bytes":            `{"text":"` + strings.Repeat("a", 4001) + `"}`,
		"over 4000 bytes, multibyte": `{"text":"` + strings.Repeat("é", 2001) + `"}`,
		"body too large":             `{"text":"` + strings.Repeat("a", 40<<10) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			script := &fakeInputExec{stdout: inputSent}
			_, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))
			rr := inputRequest(h, subagentTestKey, http.MethodPost, messagePath, body)
			if rr.Code != http.StatusBadRequest || errorCode(t, rr.Body.Bytes()) != "bad_request" {
				t.Fatalf("%d %s", rr.Code, rr.Body.String())
			}
			if script.count() != 0 {
				t.Fatal("the script ran for a body that is not a message")
			}
		})
	}
	t.Run("exactly 4000 bytes is sent, control characters removed", func(t *testing.T) {
		script := &fakeInputExec{stdout: inputSent}
		_, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))
		text := strings.Repeat("a", 3990) + "line\ntwo  "
		body, _ := json.Marshal(map[string]string{"text": "\x1b" + text + "\r\x00"})
		rr := inputRequest(h, subagentTestKey, http.MethodPost, messagePath, string(body))
		if rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
		if script.count() != 1 || script.calls[0].stdin != text {
			t.Fatalf("the script's stdin is not the cleaned text: %d runs", script.count())
		}
	})
}

// The script's token decides the status, for both routes.
func TestAgentSessionInputResults(t *testing.T) {
	missing := "runuser: failed to execute /usr/local/bin/kyber-session-input: No such file or directory\n"
	for _, tc := range []struct {
		name, path, stdout, stderr string
		err                        error
		want                       int
		code                       string
		outcome                    string
	}{
		{"message sent", messagePath, "sent\n", "", nil, 204, "", "success"},
		{"message sent, stream error after the token", messagePath, "sent\n", "", errors.New("stream reset"), 204, "", "success"},
		{"message: dialog open", messagePath, "dialog_open\n", "", nil, 409, "dialog_open", "unknown"},
		{"message: busy", messagePath, "busy\n", "", nil, 409, "busy", "unknown"},
		{"message: session restarting", messagePath, "session_restart_in_progress\n", "", nil, 409, "session_restart_in_progress", "unknown"},
		{"message: no session", messagePath, "agent_session_absent\n", "", nil, 409, "agent_session_absent", "unknown"},
		{"message: script says unsupported", messagePath, "unsupported\n", "", nil, 422, "unsupported", "unknown"},
		{"message: failed", messagePath, "failed\n", "", nil, 500, "failed", "unknown"},
		{"message: an interrupt's token is not a result", messagePath, "interrupted\n", "", nil, 500, "failed", "unknown"},
		{"message: not_working is not a message result", messagePath, "not_working\n", "", nil, 500, "failed", "unknown"},
		{"message: unknown token", messagePath, "delivered\n", "", nil, 500, "failed", "unknown"},
		{"message: no output", messagePath, "", "", nil, 500, "failed", "unknown"},
		{"message: script missing (exit 127)", messagePath, "", "", utilexec.CodeExitError{Err: errors.New("exit"), Code: 127}, 501, "runtime_image_too_old", "unknown"},
		{"message: script missing (launcher message)", messagePath, "", missing, utilexec.CodeExitError{Err: errors.New("exit"), Code: 1}, 501, "runtime_image_too_old", "unknown"},
		{"message: exec broke", messagePath, "", "", errors.New("stream reset"), 500, "failed", "unknown"},
		{"interrupted", interruptPath, "interrupted\n", "", nil, 204, "", "success"},
		{"interrupt: not working", interruptPath, "not_working\n", "", nil, 409, "not_working", "unknown"},
		{"interrupt: dialog open", interruptPath, "dialog_open\n", "", nil, 409, "dialog_open", "unknown"},
		{"interrupt: busy", interruptPath, "busy\n", "", nil, 409, "busy", "unknown"},
		{"interrupt: session restarting", interruptPath, "session_restart_in_progress\n", "", nil, 409, "session_restart_in_progress", "unknown"},
		{"interrupt: no session", interruptPath, "agent_session_absent\n", "", nil, 409, "agent_session_absent", "unknown"},
		{"interrupt: script says unsupported", interruptPath, "unsupported\n", "", nil, 422, "unsupported", "unknown"},
		{"interrupt: failed", interruptPath, "failed\n", "", nil, 500, "failed", "unknown"},
		{"interrupt: a message's token is not a result", interruptPath, "sent\n", "", nil, 500, "failed", "unknown"},
		{"interrupt: script missing", interruptPath, "", missing, utilexec.CodeExitError{Err: errors.New("exit"), Code: 127}, 501, "runtime_image_too_old", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := &fakeInputExec{stdout: tc.stdout, stderr: tc.stderr, err: tc.err}
			s, h := inputServer(t, script, subagentAgent("alpha", "codex"))
			body := ""
			if tc.path == messagePath {
				body = `{"text":"hello there"}`
			}
			rr := inputRequest(h, "logs-key", http.MethodPost, tc.path, body)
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
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("the response is cacheable")
			}
			if script.count() != 1 {
				t.Fatalf("script runs = %d, want 1", script.count())
			}
			call := script.calls[0]
			wantMode, wantStdin := sessionInputInterrupt, ""
			if tc.path == messagePath {
				wantMode, wantStdin = sessionInputMessage, "hello there"
			}
			if call.pod != "agent-alpha" || call.mode != wantMode || call.runtime != "codex" || call.stdin != wantStdin || !call.deadline {
				t.Fatalf("script call = %+v", call)
			}
			if got := answerOutcome(s); got != tc.outcome {
				t.Fatalf("audit outcome = %q, want %q", got, tc.outcome)
			}
		})
	}
}

// Refusals decided before the script: nothing is exec'd.
func TestAgentSessionInputRefusedBeforeTheScript(t *testing.T) {
	for _, path := range []string{"message", "interrupt"} {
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
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				script := &fakeInputExec{stdout: inputSent}
				_, h := inputServer(t, script, stoppedAgent("stopped", "claude-code"), subagentAgent("hermes", "hermes"), stoppedAgent("hermes-stopped", "hermes"), subagentAgent("future", "some-future-harness"))
				rr := inputRequest(h, subagentTestKey, http.MethodPost, "/api/v1/agents/"+tc.agent+"/"+path, `{"text":"hello"}`)
				if rr.Code != tc.want || errorCode(t, rr.Body.Bytes()) != tc.code {
					t.Fatalf("%d %s", rr.Code, rr.Body.String())
				}
				if script.count() != 0 {
					t.Fatal("the script ran")
				}
			})
		}
	}
	t.Run("no exec configured", func(t *testing.T) {
		_, h := inputServer(t, nil, subagentAgent("alpha", "claude-code"))
		rr := inputRequest(h, subagentTestKey, http.MethodPost, interruptPath, "")
		if rr.Code != http.StatusServiceUnavailable || errorCode(t, rr.Body.Bytes()) != "service_unavailable" {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
	})
}

// The routes follow the runtime declaration: enumerating the registry keeps
// a future runtime from being typed into before its keys are proven.
func TestAgentSessionInputFollowsTheRuntimeDeclaration(t *testing.T) {
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d descriptors", len(descriptors))
	}
	declared := 0
	for _, d := range descriptors {
		for _, path := range []string{"message", "interrupt"} {
			t.Run(d.ID+"/"+path, func(t *testing.T) {
				token := inputSent
				if path == "interrupt" {
					token = inputInterrupted
				}
				script := &fakeInputExec{stdout: token}
				_, h := inputServer(t, script, subagentAgent("alpha", d.ID))
				rr := inputRequest(h, subagentTestKey, http.MethodPost, "/api/v1/agents/alpha/"+path, `{"text":"hello"}`)
				if d.Supports(runtimes.SessionInput) {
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
	}
	if declared == 0 {
		t.Fatal("no registered runtime declares session-input")
	}
}

func TestAgentSessionInputPermissions(t *testing.T) {
	for _, route := range []string{"message", "interrupt"} {
		path := "/api/v1/agents/alpha/" + route
		other := "/api/v1/agents/beta/" + route
		for _, tc := range []struct {
			name, key, method, path string
			want                    int
			wantRuns                int
		}{
			{"no credential", "", "POST", path, http.StatusUnauthorized, 0},
			{"only transcripts:read", "reader-key", "POST", path, http.StatusForbidden, 0},
			{"lifecycle:write without agents:exec", "lifecycle-key", "POST", path, http.StatusForbidden, 0},
			{"agents:exec on another Agent", "logs-key", "POST", other, http.StatusForbidden, 0},
			{"agents:exec on this Agent", "logs-key", "POST", path, http.StatusNoContent, 1},
			{"administrator", subagentTestKey, "POST", path, http.StatusNoContent, 1},
			{"administrator on another Agent", subagentTestKey, "POST", other, http.StatusNoContent, 1},
			{"agents:exec cannot GET it", "logs-key", "GET", path, http.StatusForbidden, 0},
			{"agents:exec cannot PUT it", "logs-key", "PUT", path, http.StatusForbidden, 0},
			{"administrator GET is not allowed", subagentTestKey, "GET", path, http.StatusMethodNotAllowed, 0},
			{"agents:exec on a longer path", "logs-key", "POST", path + "/now", http.StatusForbidden, 0},
			{"agents:exec with a trailing slash", "logs-key", "POST", path + "/", http.StatusForbidden, 0},
			{"administrator on a longer path", subagentTestKey, "POST", path + "/now", http.StatusNotFound, 0},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				token := inputSent
				if route == "interrupt" {
					token = inputInterrupted
				}
				script := &fakeInputExec{stdout: token}
				s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"), subagentAgent("beta", "codex"))
				rr := inputRequest(h, tc.key, tc.method, tc.path, `{"text":"hello"}`)
				if rr.Code != tc.want {
					t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
				}
				if script.count() != tc.wantRuns {
					t.Fatalf("script runs = %d, want %d", script.count(), tc.wantRuns)
				}
				if tc.want == http.StatusForbidden && tc.method == http.MethodPost && strings.HasSuffix(tc.path, "/"+route) {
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
}

func TestSessionInputArgv(t *testing.T) {
	want := "nsenter --target 1 --mount --uts --ipc --net --pid --root --wd -- runuser -u kyber -- /usr/local/bin/kyber-session-input message codex"
	if got := strings.Join(sessionInputArgv(sessionInputMessage, "codex"), " "); got != want {
		t.Fatalf("argv = %s\nwant   %s", got, want)
	}
}

// The message goes to the script's stdin and nowhere else: not the server
// log, not the audit trail, not the Agent resource, not a Kubernetes Event
// and not a response, whatever the script then does.
func TestAgentMessageTextStaysOutOfLogsAuditResponsesAndKubernetes(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	body := `{"text":"` + messageCanary + ` line one\n` + messageCanary + ` line two"}`
	script := &fakeInputExec{}
	s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"), stoppedAgent("stopped", "claude-code"), subagentAgent("hermes", "hermes"))
	agentBefore := &kyberv1.Agent{}
	key := types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}
	if err := s.K8sClient.Get(context.Background(), key, agentBefore); err != nil {
		t.Fatal(err)
	}

	var bodies []string
	post := func(key, path, body string, want int) {
		t.Helper()
		rr := inputRequest(h, key, http.MethodPost, path, body)
		if rr.Code != want {
			t.Fatalf("status %d, want %d: %s", rr.Code, want, rr.Body.String())
		}
		bodies = append(bodies, rr.Body.String()+"\n"+strings.Join(rr.Header().Values("Retry-After"), ""))
	}
	// Every script result, each echoing the screen and the message on both
	// of its streams, as a broken or hostile script could.
	echo := "screen: " + screenCanary + " " + messageCanary
	for _, run := range []struct {
		stdout string
		err    error
		want   int
	}{
		{"sent", nil, 204},
		{"busy", nil, 409},
		{"dialog_open", nil, 409},
		{"session_restart_in_progress", nil, 409},
		{"agent_session_absent", nil, 409},
		{"unsupported", nil, 422},
		{"failed", nil, 500},
		{echo, nil, 500},
		{"sent " + messageCanary, nil, 500},
		{echo, utilexec.CodeExitError{Err: errors.New("exit " + messageCanary), Code: 1}, 500},
		{"", utilexec.CodeExitError{Err: errors.New("exit " + messageCanary), Code: 127}, 501},
		{"", errors.New("stream reset " + messageCanary), 500},
	} {
		script.mu.Lock()
		script.stdout, script.stderr, script.err = run.stdout, echo, run.err
		script.mu.Unlock()
		post("logs-key", messagePath, body, run.want)
	}
	// An interrupt that was sent a body anyway, and whose script echoes.
	for _, run := range []struct {
		stdout string
		want   int
	}{{"interrupted", 204}, {"not_working", 409}, {echo, 500}} {
		script.mu.Lock()
		script.stdout, script.stderr, script.err = run.stdout, echo, nil
		script.mu.Unlock()
		post("logs-key", interruptPath, body, run.want)
	}
	// Refusals that carry the message in their body: no permission, an
	// agent that cannot take it, a malformed body, one the decoder rejects
	// part-way through, one too long.
	runsBefore := script.count()
	post("reader-key", messagePath, body, 403)
	post("lifecycle-key", messagePath, body, 403)
	post(subagentTestKey, "/api/v1/agents/stopped/message", body, 409)
	post(subagentTestKey, "/api/v1/agents/hermes/message", body, 422)
	post(subagentTestKey, "/api/v1/agents/nobody/message", body, 404)
	post("logs-key", messagePath, strings.Replace(body, `"text"`, `"`+messageCanary+`":1,"text"`, 1), 400)
	post("logs-key", messagePath, body[:len(body)-6], 400)
	post("logs-key", messagePath, `{"text":"`+strings.Repeat(messageCanary, 300)+`"}`, 400)
	post("logs-key", messagePath, `{"text":["`+messageCanary+`"]}`, 400)
	if script.count() != runsBefore {
		t.Fatal("the script ran for a refused request")
	}

	// The script did receive it, on stdin, so the test is about the right text.
	want := messageCanary + " line one\n" + messageCanary + " line two"
	if script.count() == 0 || script.calls[0].stdin != want {
		t.Fatalf("the script was not given the message: %d runs", script.count())
	}
	for _, call := range script.calls {
		if call.mode == sessionInputInterrupt && call.stdin != "" {
			t.Fatal("an interrupt passed its request body to the script")
		}
	}

	for _, body := range bodies {
		if strings.Contains(body, messageCanary) || strings.Contains(body, screenCanary) {
			t.Fatalf("message or screen text in a response: %s", body)
		}
	}

	for _, part := range []string{`"agent":"alpha"`, `"stderr_bytes":`, `"msg":"session input"`, `"mode":"message"`, `"mode":"interrupt"`} {
		if !strings.Contains(logs.String(), part) {
			t.Fatalf("the log lacks %s, so this test proves nothing: %s", part, logs.String())
		}
	}
	if strings.Contains(logs.String(), messageCanary) || strings.Contains(logs.String(), screenCanary) {
		t.Fatalf("message or screen text in the server log:\n%s", logs.String())
	}

	seen := 0
	for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
		if rec.Event.Action == string(ScopeAgentExec) {
			seen++
		}
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(messageCanary)) || bytes.Contains(b, []byte(screenCanary)) {
			t.Fatalf("message or screen text in an audit record: %s", b)
		}
	}
	if seen == 0 {
		t.Fatal("no audit records were written, so this test proves nothing")
	}

	agentAfter := &kyberv1.Agent{}
	if err := s.K8sClient.Get(context.Background(), key, agentAfter); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agentBefore, agentAfter) {
		t.Fatal("sending a message changed the Agent resource")
	}
	events := &corev1.EventList{}
	if err := s.K8sClient.List(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	if len(events.Items) != 0 {
		t.Fatalf("sending a message wrote %d Events", len(events.Items))
	}
}

// A caller that leaves while the message is being typed does not stop it:
// the script runs to its end and the audit trail records what happened.
func TestAgentMessageSurvivesACancelledRequest(t *testing.T) {
	script := &fakeInputExec{stdout: inputSent, gate: make(chan struct{}), started: make(chan struct{}, 1)}
	s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, messagePath, strings.NewReader(`{"text":"hello"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+subagentTestKey)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()

	select {
	case <-script.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the script never started")
	}
	cancel()
	// The handler must still be inside the script, not unwinding.
	select {
	case <-done:
		t.Fatal("the request's cancellation ended the script run")
	case <-time.After(50 * time.Millisecond):
	}
	close(script.gate)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not finish")
	}

	if script.count() != 1 {
		t.Fatalf("script runs = %d, want 1", script.count())
	}
	if call := script.calls[0]; call.ctxErr != nil || !call.deadline {
		t.Fatalf("the script's context: err %v, deadline %v; want a live context with its own deadline", call.ctxErr, call.deadline)
	}
	if got := answerOutcome(s); got != "success" {
		t.Fatalf("audit outcome = %q, want success", got)
	}
}

// The script is bounded by its own timeout, not by the caller's patience.
func TestAgentSessionInputScriptTimeout(t *testing.T) {
	old := sessionInputExecTimeout
	sessionInputExecTimeout = 30 * time.Millisecond
	t.Cleanup(func() { sessionInputExecTimeout = old })

	script := &fakeInputExec{stdout: inputInterrupted, gate: make(chan struct{})}
	s, h := inputServer(t, script, subagentAgent("alpha", "claude-code"))
	rr := inputRequest(h, subagentTestKey, http.MethodPost, interruptPath, "")
	if rr.Code != http.StatusInternalServerError || errorCode(t, rr.Body.Bytes()) != "failed" {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	// The key may have gone out before the cut: the record says unknown.
	if got := answerOutcome(s); got != "unknown" {
		t.Fatalf("audit outcome = %q, want unknown", got)
	}
}
