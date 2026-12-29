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
)

// These tests reuse the pending-question read fixtures
// (routes_pending_question_test.go): the answer route reads through the same
// reader and adds one exec, faked here through Server.PendingAnswerExec.

const answerPath = "/api/v1/agents/alpha/pending-question/answer"

// answerCanary is the operator's answer text in the leak test. It is never
// in a question document, so finding it anywhere but the script's stdin is a
// leak.
const answerCanary = "ANSWER-CANARY-91c4"

// Two questions with explicit indexes: a single-select with two options and
// a multiSelect with three. The first carries questionCanary.
const answerQuestionDoc = `{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[` +
	`{"index":0,"text":"Which synthetic colour? ` + questionCanary + `","header":"Colour","options":[{"label":"Teal","description":"Pick teal"},{"label":"Plum"}],"multiSelect":false},` +
	`{"index":1,"text":"Which synthetic toppings?","options":[{"label":"Cheese"},{"label":"Olives"},{"label":"Basil"}],"multiSelect":true}]}`

const answerSingleDoc = `{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[` +
	`{"index":0,"text":"Which synthetic colour?","options":[{"label":"Teal"},{"label":"Plum"}],"multiSelect":false}]}`

// Codex after the first of two answers: the same id, only index 1 listed.
const answerSecondOnlyDoc = `{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[` +
	`{"index":1,"text":"Which synthetic toppings?","options":[{"label":"Cheese"},{"label":"Olives"},{"label":"Basil"}],"multiSelect":true}]}`

const answerBothBody = `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1},{"index":1,"options":[0,2]}]}`
const answerSingleBody = `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1}]}`

// fakeAnswerExec is the in-pod script.
type fakeAnswerExec struct {
	mu     sync.Mutex
	calls  []answerExecCall
	stdout string
	stderr string
	err    error
	// gate, when set, holds each run until it is closed. started receives
	// once a run is waiting on it.
	gate    chan struct{}
	started chan struct{}
}

type answerExecCall struct {
	pod, runtime, stdin string
	deadline            bool
	// ctxErr is the context's state when the script finished.
	ctxErr error
}

func (f *fakeAnswerExec) exec(ctx context.Context, pod, runtimeID string, stdin io.Reader) ([]byte, []byte, error) {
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
	f.calls = append(f.calls, answerExecCall{pod: pod, runtime: runtimeID, stdin: string(body), deadline: hasDeadline, ctxErr: ctx.Err()})
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return []byte(f.stdout), []byte(f.stderr), f.err
}

func (f *fakeAnswerExec) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// answerServer is subagentServer plus the script fake and a key that holds
// lifecycle:write (and transcripts:read) but not agents:exec. "logs-key"
// holds agents:exec on alpha only; "reader-key" holds transcripts:read.
func answerServer(t *testing.T, reader *fakeSubagentExec, script *fakeAnswerExec, objs ...client.Object) (*Server, http.Handler) {
	t.Helper()
	old1, old2 := pendingAnswerConfirmTimeout, pendingAnswerConfirmInterval
	pendingAnswerConfirmTimeout, pendingAnswerConfirmInterval = 150*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { pendingAnswerConfirmTimeout, pendingAnswerConfirmInterval = old1, old2 })
	// A second Server over the fixture's objects: the first BuildHandler is
	// what registers a Server's keys.
	base, _ := subagentServer(t, reader, objs...)
	s := &Server{
		SecurityAudit: testutil.NewSecurityAudit(),
		APIKey:        base.APIKey,
		Namespace:     base.Namespace,
		K8sClient:     base.K8sClient,
		SubagentExec:  base.SubagentExec,
		Callers: append(append([]ScopedCaller(nil), base.Callers...),
			ScopedCaller{Name: "lifecycle", Key: "lifecycle-key", PrincipalID: "principal_lifecycle", TenantID: "tenant_fixture", CredentialID: "credential_lifecycle", CredentialGeneration: 1, Scopes: []string{"lifecycle:write", "transcripts:read"}, AgentResources: []string{"kyber-system/alpha"}}),
	}
	if script != nil {
		s.PendingAnswerExec = script.exec
	}
	return s, s.BuildHandler()
}

func answerPost(h http.Handler, key, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// readerSequence answers the first read with first and every later read
// with the next of later, repeating the last.
func readerSequence(first string, later ...string) *fakeSubagentExec {
	var mu sync.Mutex
	n := 0
	return &fakeSubagentExec{respond: func([]string) string {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == 1 || len(later) == 0 {
			return first
		}
		if n-2 < len(later) {
			return later[n-2]
		}
		return later[len(later)-1]
	}}
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if out.Error.Code != "" {
		return out.Error.Code
	}
	return out.Result
}

// answerOutcome is the outcome of the last agents:exec completion record.
func answerOutcome(s *Server) string {
	outcome := ""
	for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
		if rec.Event.Action == string(ScopeAgentExec) && rec.Event.Phase == "completion" {
			outcome = rec.Event.Outcome
		}
	}
	return outcome
}

func TestPendingQuestionAnswerBodyValidation(t *testing.T) {
	long := strings.Repeat("a", pendingAnswerMaxTextBytes+1)
	for _, tc := range []struct{ name, body string }{
		{"empty", ``},
		{"not JSON", `answer`},
		{"an array", `[]`},
		{"unknown field", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1}],"runtime":"codex"}`},
		{"unknown answer field", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1,"label":"Teal"}]}`},
		{"trailing data", answerSingleBody + `{}`},
		{"no id", `{"answers":[{"index":0,"option":1}]}`},
		{"id with a path", `{"id":"../x","answers":[{"index":0,"option":1}]}`},
		{"id too long", `{"id":"` + strings.Repeat("a", 129) + `","answers":[{"index":0,"option":1}]}`},
		{"no answers", `{"id":"toolu_01SyntheticAsk"}`},
		{"empty answers", `{"id":"toolu_01SyntheticAsk","answers":[]}`},
		{"too many answers", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":0},{"index":1,"option":0},{"index":2,"option":0},{"index":3,"option":0},{"index":4,"option":0}]}`},
		{"no index", `{"id":"toolu_01SyntheticAsk","answers":[{"option":1}]}`},
		{"negative index", `{"id":"toolu_01SyntheticAsk","answers":[{"index":-1,"option":1}]}`},
		{"index out of bounds", `{"id":"toolu_01SyntheticAsk","answers":[{"index":256,"option":1}]}`},
		{"fractional index", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0.5,"option":1}]}`},
		{"duplicate index", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1},{"index":0,"text":"plum"}]}`},
		{"no answer", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0}]}`},
		{"negative option", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":-1}]}`},
		{"option as a string", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":"1"}]}`},
		{"option and text", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1,"text":"plum"}]}`},
		{"option and options", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1,"options":[1]}]}`},
		{"no options and no text", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"options":[]}]}`},
		{"repeated option", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"options":[1,1]}]}`},
		{"negative in options", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"options":[0,-2]}]}`},
		{"too many options", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"options":[0,1,2,3,4,5,6,7,8,9,10,11,12]}]}`},
		{"empty text", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":""}]}`},
		{"blank text", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":" \n\t "}]}`},
		{"text of control characters only", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"\u001b\u0007\r"}]}`},
		{"text too long", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"` + long + `"}]}`},
		{"blank text beside options", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"options":[0],"text":"  "}]}`},
		{"body too large", `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"` + strings.Repeat("a", pendingAnswerMaxBodyBytes) + `"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, script := &fakeSubagentExec{stdout: answerQuestionDoc}, &fakeAnswerExec{stdout: answerSent}
			_, h := answerServer(t, reader, script, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			rr := answerPost(h, subagentTestKey, answerPath, tc.body)
			if rr.Code != http.StatusBadRequest || errorCode(t, rr.Body.Bytes()) != "bad_request" {
				t.Fatalf("%d %s", rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Error("the refusal is cacheable")
			}
			if reader.count() != 0 || script.count() != 0 {
				t.Fatalf("a malformed body reached the pod: %d reads, %d script runs", reader.count(), script.count())
			}
		})
	}
}

func TestPendingQuestionAnswerResults(t *testing.T) {
	nine := `{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[{"index":0,"text":"Which?","options":[{"label":"a"},{"label":"b"},{"label":"c"},{"label":"d"},{"label":"e"},{"label":"f"},{"label":"g"},{"label":"h"},{"label":"i"}],"multiSelect":false}]}`
	other := `{"pending":true,"id":"wait-11111111-2222-3333-4444-555555555555","kind":"other","questions":[]}`
	renamed := strings.Replace(answerQuestionDoc, "toolu_01SyntheticAsk", "toolu_02Next", 1)
	stopped := subagentAgent("alpha", "claude-code")
	stopped.Status.Phase = kyberv1.AgentPhaseStopped
	running := []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}
	exit := func(code int) error { return utilexec.CodeExitError{Err: errors.New("exit"), Code: code} }

	for _, tc := range []struct {
		name string
		objs []client.Object
		body string
		// reads: the document before the script, then the ones after it.
		before string
		after  []string
		// The script's run.
		stdout, stderr string
		err            error
		noScriptSeam   bool

		wantStatus  int
		wantCode    string // error code, or the result of a 200
		wantRuns    int    // script runs
		wantReads   int    // when not 0: reads of the question, the one before the script included
		wantOutcome string // the audit completion's outcome
	}{
		// Before the pod is touched.
		{name: "unknown agent", body: answerBothBody, wantStatus: 404, wantCode: "not_found", wantOutcome: "failure"},
		{name: "agent not running", objs: []client.Object{stopped}, body: answerBothBody, wantStatus: 409, wantCode: "agent_not_running", wantOutcome: "failure"},
		{name: "runtime without an answerer", objs: []client.Object{subagentAgent("alpha", "hermes"), subagentPod("alpha", "uid-1")}, body: answerBothBody, wantStatus: 501, wantCode: "not_implemented", wantOutcome: "failure"},
		{name: "exec not configured", objs: running, body: answerBothBody, noScriptSeam: true, wantStatus: 503, wantCode: "service_unavailable", wantOutcome: "failure"},
		{name: "no pod", objs: []client.Object{subagentAgent("alpha", "claude-code")}, body: answerBothBody, wantStatus: 409, wantCode: "agent_not_running", wantOutcome: "failure"},

		// The fresh read decides whether the answers still fit.
		{name: "nothing pending", objs: running, body: answerBothBody, before: noQuestionDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "a wait that is not a question", objs: running, body: `{"id":"wait-11111111-2222-3333-4444-555555555555","answers":[{"index":0,"text":"go on"}]}`, before: other, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "another question now", objs: running, body: answerBothBody, before: renamed, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "too few answers", objs: running, body: answerSingleBody, before: answerQuestionDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "too many answers", objs: running, body: answerBothBody, before: answerSingleDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "an index that is not listed", objs: running, body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1},{"index":2,"options":[0]}]}`, before: answerQuestionDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "option out of range", objs: running, body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":2}]}`, before: answerSingleDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "one of the options out of range", objs: running, body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1},{"index":1,"options":[0,3]}]}`, before: answerQuestionDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "options on a single-select", objs: running, body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"options":[1]}]}`, before: answerSingleDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "option on a multiSelect", objs: running, body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":1},{"index":1,"option":0}]}`, before: answerQuestionDoc, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "more options than the keys reach", objs: running, body: answerSingleBody, before: nine, wantStatus: 422, wantCode: "unsupported", wantOutcome: "failure"},
		{name: "the read fails", objs: running, body: answerBothBody, before: `{"error":"internal"}`, wantStatus: 502, wantCode: "pending_question_read_failed", wantOutcome: "failure"},

		// The script's tokens.
		{name: "sent and closed", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{answerQuestionDoc, noQuestionDoc}, stdout: "sent\n", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and another question follows", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{renamed}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		// closed is only what a read showed: a wait that cannot be read, a
		// failed read and a document that is not valid do not show it.
		{name: "sent and a wait that cannot be read follows", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{other}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent, a wait that cannot be read, then nothing pending", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{other, other, noQuestionDoc}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent, unreadable, then nothing pending", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{`{"error":"internal"}`, noQuestionDoc}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and an invalid document", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{`{"pending":true,"kind":"question"}`}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and an oversized document", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{`{"pending":false,"pad":"` + strings.Repeat("x", 1<<20) + `"}`}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and not JSON", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{"not a document"}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent, still open, then unreadable", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{answerQuestionDoc, `{"error":"internal"}`}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and the answered index is no longer listed", objs: running, body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"plum"}]}`, before: answerSingleDoc, after: []string{answerSecondOnlyDoc}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and still open", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{answerQuestionDoc}, stdout: " sent \n", wantStatus: 200, wantCode: "still_open", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and one answered index still listed", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{answerSecondOnlyDoc}, stdout: "sent", wantStatus: 200, wantCode: "still_open", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and unreadable", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{`{"error":"internal"}`}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "busy", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "busy\n", wantStatus: 409, wantCode: "busy", wantRuns: 1, wantOutcome: "unknown"},
		{name: "not on screen", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "not_on_screen\n", wantStatus: 409, wantCode: "not_on_screen", wantRuns: 1, wantOutcome: "unknown"},
		{name: "question changed in the pod", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "question_changed\n", wantStatus: 409, wantCode: "question_changed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "session restarting", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "session_restart_in_progress\n", wantStatus: 409, wantCode: "session_restart_in_progress", wantRuns: 1, wantOutcome: "unknown"},
		{name: "no session", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "agent_session_absent\n", wantStatus: 409, wantCode: "agent_session_absent", wantRuns: 1, wantOutcome: "unknown"},
		{name: "unsupported by the script", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "unsupported\n", wantStatus: 422, wantCode: "unsupported", wantRuns: 1, wantOutcome: "unknown"},
		{name: "failed", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "failed\n", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "a token with a non-zero exit", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "not_on_screen\n", err: exit(1), wantStatus: 409, wantCode: "not_on_screen", wantRuns: 1, wantOutcome: "unknown"},
		// The token is the last thing the script writes: an exec error after
		// it does not unsend the keys.
		{name: "sent and the exec stream errors: sent, then polled", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{answerQuestionDoc, noQuestionDoc}, stdout: "sent\n", err: errors.New("stream reset"), wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent with a non-zero exit: sent, then polled", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{answerQuestionDoc}, stdout: "sent\n", err: exit(1), wantStatus: 200, wantCode: "still_open", wantRuns: 1, wantOutcome: "success"},
		// Part of the key sequence went out: said as it is, audited as done,
		// and not polled (the reads would say "still open", which is expected).
		{name: "partly sent", objs: running, body: answerBothBody, before: answerQuestionDoc, after: []string{noQuestionDoc}, stdout: "partly_sent\n", wantStatus: 200, wantCode: "partly_sent", wantRuns: 1, wantReads: 1, wantOutcome: "success"},
		{name: "partly sent and the exec stream errors", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "partly_sent\n", err: errors.New("stream reset"), wantStatus: 200, wantCode: "partly_sent", wantRuns: 1, wantReads: 1, wantOutcome: "success"},
		{name: "no output", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "an unknown token", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "delivered\n", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "two tokens", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "sent\nsent\n", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "a token and more", objs: running, body: answerBothBody, before: answerQuestionDoc, stdout: "sent to the agent", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "a crash", objs: running, body: answerBothBody, before: answerQuestionDoc, stderr: "Traceback (most recent call last):", err: exit(1), wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "the exec itself fails", objs: running, body: answerBothBody, before: answerQuestionDoc, err: errors.New("stream reset"), wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},

		// An image built before the script existed.
		{name: "script missing: exit 127", objs: running, body: answerBothBody, before: answerQuestionDoc, err: exit(127), wantStatus: 501, wantCode: "runtime_image_too_old", wantRuns: 1, wantOutcome: "unknown"},
		{name: "script missing: exit 126", objs: running, body: answerBothBody, before: answerQuestionDoc, err: exit(126), wantStatus: 501, wantCode: "runtime_image_too_old", wantRuns: 1, wantOutcome: "unknown"},
		{name: "script missing: the launcher says so", objs: running, body: answerBothBody, before: answerQuestionDoc, stderr: "runuser: failed to execute /usr/local/bin/kyber-answer-question: No such file or directory\n", err: exit(1), wantStatus: 501, wantCode: "runtime_image_too_old", wantRuns: 1, wantOutcome: "unknown"},
		{name: "a command missing inside the script is not a missing script", objs: running, body: answerBothBody, before: answerQuestionDoc, stderr: "/usr/local/bin/kyber-answer-question: line 60: flock: command not found\n", err: exit(1), wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "another script missing is not this one", objs: running, body: answerBothBody, before: answerQuestionDoc, stderr: "runuser: failed to execute /usr/local/bin/kyber-compact-session: No such file or directory\n", err: exit(1), wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := readerSequence(tc.before, tc.after...)
			script := &fakeAnswerExec{stdout: tc.stdout, stderr: tc.stderr, err: tc.err}
			s, h := answerServer(t, reader, script, tc.objs...)
			if tc.noScriptSeam {
				s.PendingAnswerExec = nil
			}
			rr := answerPost(h, subagentTestKey, answerPath, tc.body)
			if rr.Code != tc.wantStatus || errorCode(t, rr.Body.Bytes()) != tc.wantCode {
				t.Fatalf("%d %s, want %d %s", rr.Code, rr.Body.String(), tc.wantStatus, tc.wantCode)
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Error("the response is cacheable")
			}
			if tc.wantStatus == http.StatusOK && strings.TrimSpace(rr.Body.String()) != `{"result":"`+tc.wantCode+`"}` {
				t.Errorf("a 200 carries more than its result: %s", rr.Body.String())
			}
			if script.count() != tc.wantRuns {
				t.Fatalf("script runs = %d, want %d", script.count(), tc.wantRuns)
			}
			if tc.wantReads != 0 && reader.count() != tc.wantReads {
				t.Errorf("question reads = %d, want %d", reader.count(), tc.wantReads)
			}
			if got := answerOutcome(s); got != tc.wantOutcome {
				t.Errorf("audit outcome = %q, want %q", got, tc.wantOutcome)
			}
			for _, leak := range []string{questionCanary, "Traceback", "No such file", "command not found", "stream reset"} {
				if strings.Contains(rr.Body.String(), leak) {
					t.Errorf("the response quotes %q: %s", leak, rr.Body.String())
				}
			}
		})
	}
}

// The answer route never uses the read route's cache: a question another
// viewer read a moment ago can have been answered since.
func TestPendingQuestionAnswerReadsFresh(t *testing.T) {
	reader := readerSequence(answerQuestionDoc, noQuestionDoc)
	script := &fakeAnswerExec{stdout: answerSent}
	_, h := answerServer(t, reader, script, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pending":true`) {
		t.Fatalf("read: %d %s", rr.Code, rr.Body.String())
	}
	// The cache now holds the question; the agent's disk no longer does.
	rr := answerPost(h, subagentTestKey, answerPath, answerBothBody)
	if rr.Code != http.StatusConflict || errorCode(t, rr.Body.Bytes()) != "question_changed" {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	if reader.count() != 2 || script.count() != 0 {
		t.Fatalf("reads = %d (want 2), script runs = %d (want 0)", reader.count(), script.count())
	}
	// And the fresh read is what the read route's viewers see next.
	if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question"); !strings.Contains(rr.Body.String(), `"pending":false`) || reader.count() != 2 {
		t.Fatalf("after the answer: %s (reads %d)", rr.Body.String(), reader.count())
	}
}

func TestPendingQuestionAnswerPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, key, method, path string
		want                    int
		wantRuns                int
	}{
		{"no credential", "", "POST", answerPath, http.StatusUnauthorized, 0},
		{"only transcripts:read", "reader-key", "POST", answerPath, http.StatusForbidden, 0},
		{"lifecycle:write without agents:exec", "lifecycle-key", "POST", answerPath, http.StatusForbidden, 0},
		{"agents:exec on another Agent", "logs-key", "POST", "/api/v1/agents/beta/pending-question/answer", http.StatusForbidden, 0},
		{"agents:exec on this Agent", "logs-key", "POST", answerPath, http.StatusOK, 1},
		{"administrator", subagentTestKey, "POST", answerPath, http.StatusOK, 1},
		{"administrator on another Agent", subagentTestKey, "POST", "/api/v1/agents/beta/pending-question/answer", http.StatusOK, 1},
		{"agents:exec cannot GET it", "logs-key", "GET", answerPath, http.StatusForbidden, 0},
		{"agents:exec cannot PUT it", "logs-key", "PUT", answerPath, http.StatusForbidden, 0},
		{"administrator GET is not a route", subagentTestKey, "GET", answerPath, http.StatusNotFound, 0},
		{"agents:exec on a longer path", "logs-key", "POST", answerPath + "/now", http.StatusForbidden, 0},
		{"agents:exec with a trailing slash", "logs-key", "POST", answerPath + "/", http.StatusForbidden, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := readerSequence(answerQuestionDoc, noQuestionDoc)
			script := &fakeAnswerExec{stdout: answerSent}
			s, h := answerServer(t, reader, script, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"), subagentAgent("beta", "codex"), subagentPod("beta", "uid-2"))
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(answerBothBody))
			if tc.key != "" {
				req.Header.Set("Authorization", "Bearer "+tc.key)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if script.count() != tc.wantRuns {
				t.Fatalf("script runs = %d, want %d", script.count(), tc.wantRuns)
			}
			if tc.want != http.StatusOK && reader.count() != 0 {
				t.Fatal("the pod was read for a request that was not allowed")
			}
			if tc.want == http.StatusForbidden && tc.method == http.MethodPost && strings.HasSuffix(tc.path, "/pending-question/answer") {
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

// What the script is told comes from the agent's disk; from the caller come
// the id (checked against it), the positions and the text.
func TestPendingQuestionAnswerScriptInput(t *testing.T) {
	for _, tc := range []struct {
		name, runtime, doc, body, want string
	}{
		{
			name: "an option and options with text", runtime: "claude-code", doc: answerQuestionDoc,
			// Given out of order, with the labels a caller might try to supply left out.
			body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":1,"options":[0,2],"text":"extra olives"},{"index":0,"option":1}]}`,
			want: `{"id":"toolu_01SyntheticAsk","questions":[` +
				`{"index":0,"text":"Which synthetic colour? ` + questionCanary + `","options":["Teal","Plum"],"multiSelect":false,"answer":{"option":1}},` +
				`{"index":1,"text":"Which synthetic toppings?","options":["Cheese","Olives","Basil"],"multiSelect":true,"answer":{"options":[0,2],"text":"extra olives"}}]}`,
		},
		{
			name: "text, cleaned of control characters but not newlines", runtime: "codex", doc: answerSingleDoc,
			body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"line one\r\nline\ttwo \u001b[31m\u0000 \"quoted\" $(x) 'é'"}]}`,
			want: `{"id":"toolu_01SyntheticAsk","questions":[{"index":0,"text":"Which synthetic colour?","options":["Teal","Plum"],"multiSelect":false,"answer":{"text":"line one\nlinetwo [31m \"quoted\" $(x) 'é'"}}]}`,
		},
		{
			name: "the first option", runtime: "codex", doc: answerSingleDoc,
			body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"option":0}]}`,
			want: `{"id":"toolu_01SyntheticAsk","questions":[{"index":0,"text":"Which synthetic colour?","options":["Teal","Plum"],"multiSelect":false,"answer":{"option":0}}]}`,
		},
		{
			name: "text only on a multiSelect, and a later index alone", runtime: "codex", doc: answerSecondOnlyDoc,
			body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":1,"options":[],"text":"none of them"}]}`,
			want: `{"id":"toolu_01SyntheticAsk","questions":[{"index":1,"text":"Which synthetic toppings?","options":["Cheese","Olives","Basil"],"multiSelect":true,"answer":{"options":[],"text":"none of them"}}]}`,
		},
		{
			name: "text of exactly the limit", runtime: "claude-code", doc: answerSingleDoc,
			body: `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"` + strings.Repeat("a", pendingAnswerMaxTextBytes) + `"}]}`,
			want: `{"id":"toolu_01SyntheticAsk","questions":[{"index":0,"text":"Which synthetic colour?","options":["Teal","Plum"],"multiSelect":false,"answer":{"text":"` + strings.Repeat("a", pendingAnswerMaxTextBytes) + `"}}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := readerSequence(tc.doc, noQuestionDoc)
			script := &fakeAnswerExec{stdout: answerSent}
			_, h := answerServer(t, reader, script, subagentAgent("alpha", tc.runtime), subagentPod("alpha", "uid-1"))
			rr := answerPost(h, subagentTestKey, answerPath+"?runtime=hermes&id=other", tc.body)
			if rr.Code != http.StatusOK || errorCode(t, rr.Body.Bytes()) != answerResultClosed {
				t.Fatalf("%d %s", rr.Code, rr.Body.String())
			}
			call := script.calls[0]
			if call.pod != "agent-alpha" || call.runtime != tc.runtime || !call.deadline {
				t.Fatalf("script call = pod %q runtime %q deadline %v", call.pod, call.runtime, call.deadline)
			}
			var got, want any
			if err := json.Unmarshal([]byte(call.stdin), &got); err != nil {
				t.Fatalf("stdin is not JSON: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("stdin = %s\nwant    %s", call.stdin, tc.want)
			}
		})
	}
}

// The command is fixed but for the runtime id, and the answer is in none of it.
func TestPendingAnswerArgv(t *testing.T) {
	want := "nsenter --target 1 --mount --uts --ipc --net --pid --root --wd -- runuser -u kyber -- /usr/local/bin/kyber-answer-question codex"
	if got := strings.Join(pendingAnswerArgv("codex"), " "); got != want {
		t.Fatalf("argv = %s\nwant   %s", got, want)
	}
}

// The answer goes to the script's stdin and nowhere else: not the server
// log, not the audit trail, not the Agent resource, not a Kubernetes Event
// and not a response, whatever the script then does.
func TestPendingQuestionAnswerTextStaysOutOfLogsAuditResponsesAndKubernetes(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	body := `{"id":"toolu_01SyntheticAsk","answers":[{"index":0,"text":"` + answerCanary + ` first"},{"index":1,"options":[1],"text":"` + answerCanary + ` second"}]}`
	reader := &fakeSubagentExec{}
	script := &fakeAnswerExec{}
	s, h := answerServer(t, reader, script, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	agentBefore := &kyberv1.Agent{}
	key := types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}
	if err := s.K8sClient.Get(context.Background(), key, agentBefore); err != nil {
		t.Fatal(err)
	}

	var bodies []string
	post := func(key, body string, want int) {
		t.Helper()
		rr := answerPost(h, key, answerPath, body)
		if rr.Code != want {
			t.Fatalf("status %d, want %d: %s", rr.Code, want, rr.Body.String())
		}
		bodies = append(bodies, rr.Body.String()+"\n"+strings.Join(rr.Header().Values("Retry-After"), ""))
	}
	// Every script result, each echoing the screen (question and answer) on
	// both of its streams, as a broken or hostile script could.
	echo := "screen: " + questionCanary + " " + answerCanary
	for _, run := range []struct {
		stdout string
		err    error
		after  string
		want   int
	}{
		{"sent", nil, noQuestionDoc, 200},
		{"sent", nil, answerQuestionDoc, 200},
		{"sent", nil, `{"error":"` + answerCanary + `"}`, 200},
		{"busy", nil, "", 409},
		{"not_on_screen", nil, "", 409},
		{"question_changed", nil, "", 409},
		{"session_restart_in_progress", nil, "", 409},
		{"agent_session_absent", nil, "", 409},
		{"unsupported", nil, "", 422},
		{"failed", nil, "", 500},
		{echo, nil, "", 500},
		{"sent " + answerCanary, nil, "", 500},
		{echo, utilexec.CodeExitError{Err: errors.New("exit " + answerCanary), Code: 1}, "", 500},
		{"", utilexec.CodeExitError{Err: errors.New("exit"), Code: 127}, "", 501},
		{"", errors.New("stream reset " + answerCanary), "", 500},
	} {
		reads := 0
		after := run.after
		reader.respond = func([]string) string {
			reads++
			if reads == 1 {
				return answerQuestionDoc
			}
			return after
		}
		script.mu.Lock()
		script.stdout, script.stderr, script.err = run.stdout, echo, run.err
		script.mu.Unlock()
		post("logs-key", body, run.want)
	}
	// Refusals that carry the answer in their body: no permission, a
	// question that is gone, an answer that does not fit, a malformed body
	// and one the decoder rejects part-way through.
	post("reader-key", body, 403)
	post("lifecycle-key", body, 403)
	reader.respond = func([]string) string { return noQuestionDoc }
	post("logs-key", body, 409)
	reader.respond = func([]string) string { return answerSingleDoc }
	post("logs-key", body, 409)
	post("logs-key", strings.Replace(body, `"index":1`, `"index":0`, 1), 400)
	post("logs-key", strings.Replace(body, `"options":[1]`, `"option":1`, 1), 400)
	post("logs-key", body[:len(body)-12], 400)
	post("logs-key", strings.Replace(body, `"id"`, `"`+answerCanary+`":1,"id"`, 1), 400)
	post("logs-key", `{"id":"`+answerCanary+`!","answers":[{"index":0,"text":"`+answerCanary+`"}]}`, 400)

	// The script did receive it, on stdin, so the test is about the right text.
	if script.count() == 0 || !strings.Contains(script.calls[0].stdin, answerCanary+" first") || !strings.Contains(script.calls[0].stdin, answerCanary+" second") {
		t.Fatalf("the script was not given the answer: %+v", script.calls)
	}

	for _, body := range bodies {
		if strings.Contains(body, answerCanary) || strings.Contains(body, questionCanary) {
			t.Fatalf("answer or question text in a response: %s", body)
		}
	}

	for _, part := range []string{`"agent":"alpha"`, `"stderr_bytes":`, `"msg":"pending-question answer"`} {
		if !strings.Contains(logs.String(), part) {
			t.Fatalf("the log lacks %s, so this test proves nothing: %s", part, logs.String())
		}
	}
	if strings.Contains(logs.String(), answerCanary) || strings.Contains(logs.String(), questionCanary) {
		t.Fatalf("answer or question text in the server log:\n%s", logs.String())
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
		if bytes.Contains(b, []byte(answerCanary)) || bytes.Contains(b, []byte(questionCanary)) {
			t.Fatalf("answer or question text in an audit record: %s", b)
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
		t.Fatal("answering the pending question changed the Agent resource")
	}
	events := &corev1.EventList{}
	if err := s.K8sClient.List(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	if len(events.Items) != 0 {
		t.Fatalf("answering the pending question wrote %d Events", len(events.Items))
	}
}

// A caller that leaves while the keys are being typed does not stop them:
// the script runs to its end and the audit trail records what happened.
func TestPendingQuestionAnswerSurvivesACancelledRequest(t *testing.T) {
	reader := readerSequence(answerQuestionDoc, noQuestionDoc)
	script := &fakeAnswerExec{stdout: answerSent, gate: make(chan struct{}), started: make(chan struct{}, 1)}
	s, h := answerServer(t, reader, script, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, answerPath, strings.NewReader(answerBothBody)).WithContext(ctx)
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
func TestPendingQuestionAnswerScriptTimeout(t *testing.T) {
	old := pendingAnswerExecTimeout
	pendingAnswerExecTimeout = 30 * time.Millisecond
	t.Cleanup(func() { pendingAnswerExecTimeout = old })

	reader := readerSequence(answerQuestionDoc)
	script := &fakeAnswerExec{stdout: answerSent, gate: make(chan struct{})}
	s, h := answerServer(t, reader, script, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	rr := answerPost(h, subagentTestKey, answerPath, answerBothBody)
	if rr.Code != http.StatusInternalServerError || errorCode(t, rr.Body.Bytes()) != "failed" {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	// Keys may have gone out before the cut: the record says unknown.
	if got := answerOutcome(s); got != "unknown" {
		t.Fatalf("audit outcome = %q, want unknown", got)
	}
}

func TestCleanAnswerText(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"yes", "yes", true},
		{"two\nlines", "two\nlines", true},
		{"a\r\nb\tc\x1b[0m\x7f\u0085d", "a\nbc[0md", true},
		{"  padded  ", "  padded  ", true},
		{"é漢字🙂", "é漢字🙂", true},
		{"", "", false},
		{" \n ", "", false},
		{"\x00\x1b", "", false},
		{strings.Repeat("é", pendingAnswerMaxTextBytes/2), strings.Repeat("é", pendingAnswerMaxTextBytes/2), true},
		{strings.Repeat("é", pendingAnswerMaxTextBytes/2) + "a", "", false},
		// The limit applies after cleaning.
		{strings.Repeat("a", pendingAnswerMaxTextBytes) + "\r\r", strings.Repeat("a", pendingAnswerMaxTextBytes), true},
	} {
		got, ok := cleanAnswerText(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("cleanAnswerText(%.20q) = %.20q, %v; want %.20q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
