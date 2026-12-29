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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/matty-v/kyber/internal/testutil"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/pendingquestion"
	"github.com/matty-v/kyber/pkg/subagents"
)

// These tests reuse the subagent route fixtures (routes_subagents_test.go,
// subagent_stream_test.go): the endpoint runs on the same machinery.

// questionCanary is in every part of the sample question a control plane
// could leak: the question, its header, an option label and a description.
const questionCanary = "CANARY-7f3a"

const sampleQuestionDoc = `{"pending":true,"id":"toolu_01SyntheticAsk","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[` +
	`{"index":0,"text":"Which synthetic colour? ` + questionCanary + `","header":"Colour ` + questionCanary + `","options":[{"label":"Teal ` + questionCanary + `","description":"Pick teal ` + questionCanary + `"},{"label":"Plum"}],"multiSelect":false},` +
	`{"index":1,"text":"Which synthetic toppings?","options":[],"multiSelect":true}]}`

const noQuestionDoc = `{"pending":false}`

type pendingQuestionBody struct {
	Supported  *bool  `json:"supported"`
	ObservedAt string `json:"observedAt"`
	pendingquestion.Document
}

func decodePendingQuestionBody(t *testing.T, body []byte) pendingQuestionBody {
	t.Helper()
	var out pendingQuestionBody
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	return out
}

func TestPendingQuestionHappyPath(t *testing.T) {
	exec := &fakeSubagentExec{stdout: sampleQuestionDoc}
	_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"), subagentAgent("beta", "codex"), subagentPod("beta", "uid-2"))

	rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Error("the pending question is cacheable")
	}
	body := decodePendingQuestionBody(t, rr.Body.Bytes())
	if body.Supported == nil || !*body.Supported || body.ObservedAt == "" {
		t.Fatalf("body = %s", rr.Body.String())
	}
	var want pendingquestion.Document
	if err := json.Unmarshal([]byte(sampleQuestionDoc), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body.Document, want) {
		t.Fatalf("document = %+v\nwant       %+v", body.Document, want)
	}
	// The wire shape, not just the Go view of it.
	for _, part := range []string{`"pending":true`, `"id":"toolu_01SyntheticAsk"`, `"kind":"question"`, `"askedAt":"2026-12-19T09:12:00.000Z"`,
		`{"label":"Plum"}`, `"options":[],"multiSelect":true`} {
		if !strings.Contains(rr.Body.String(), part) {
			t.Errorf("body lacks %s: %s", part, rr.Body.String())
		}
	}

	// The whole exec is chosen by the control plane: the fixed program, the
	// tailer container, and an argv built from the Agent and its pod only.
	call := exec.calls[0]
	wantArgv := pendingquestion.Argv("claude-code", subagentPodStart.UnixMilli())
	if call.pod != "agent-alpha" || call.container != subagents.ContainerName || !reflect.DeepEqual(call.argv, wantArgv) || call.stdin != pendingquestion.Script || !call.deadline {
		t.Fatalf("exec call = pod %q container %q argv %v deadline %v stdinIsScript %v", call.pod, call.container, call.argv, call.deadline, call.stdin == pendingquestion.Script)
	}
	if call.stdin == subagents.HelperScript {
		t.Fatal("the subagent reader was sent instead of the pending-question reader")
	}

	// Nothing the caller sends reaches the argv.
	rr = subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question?reader=codex&after=7&id=x&harness=1")
	if rr.Code != http.StatusOK {
		t.Fatalf("with query: %d %s", rr.Code, rr.Body.String())
	}
	if got := exec.calls[len(exec.calls)-1]; !reflect.DeepEqual(got.argv, wantArgv) || got.pod != "agent-alpha" {
		t.Fatalf("exec with query = pod %q argv %v, want %v", got.pod, got.argv, wantArgv)
	}

	// Codex is served by its own reader, chosen from the Agent's runtime
	// (never from the query), in the same container.
	before := len(exec.calls)
	rr = subagentGet(h, subagentTestKey, "/api/v1/agents/beta/pending-question?reader=claude-code")
	if rr.Code != http.StatusOK {
		t.Fatalf("codex: %d %s", rr.Code, rr.Body.String())
	}
	if body := decodePendingQuestionBody(t, rr.Body.Bytes()); body.Supported == nil || !*body.Supported || !reflect.DeepEqual(body.Document, want) {
		t.Fatalf("codex: body = %s", rr.Body.String())
	}
	if len(exec.calls) != before+1 {
		t.Fatalf("codex: %d reader runs, want 1", len(exec.calls)-before)
	}
	codexArgv := pendingquestion.Argv("codex", subagentPodStart.UnixMilli())
	if got := exec.calls[before]; got.pod != "agent-beta" || got.container != subagents.ContainerName || !reflect.DeepEqual(got.argv, codexArgv) || got.stdin != pendingquestion.Script {
		t.Fatalf("codex exec = pod %q container %q argv %v, want %v", got.pod, got.container, got.argv, codexArgv)
	}

	t.Run("nothing pending", func(t *testing.T) {
		exec := &fakeSubagentExec{stdout: noQuestionDoc}
		_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
		body := decodePendingQuestionBody(t, rr.Body.Bytes())
		if rr.Code != http.StatusOK || body.Pending || body.Supported == nil || !*body.Supported || body.ObservedAt == "" {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
		for _, absent := range []string{`"id"`, `"kind"`, `"askedAt"`, `"questions"`} {
			if strings.Contains(rr.Body.String(), absent) {
				t.Errorf("nothing-pending body carries %s: %s", absent, rr.Body.String())
			}
		}
	})

	// The harness is waiting for input but the question could not be read:
	// the reader reports that and nothing else.
	t.Run("waiting without a readable question", func(t *testing.T) {
		exec := &fakeSubagentExec{stdout: `{"pending":true,"id":"wait-11111111-2222-3333-4444-555555555555","kind":"other","questions":[]}`}
		_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
		body := decodePendingQuestionBody(t, rr.Body.Bytes())
		if rr.Code != http.StatusOK || !body.Pending || body.Kind != pendingquestion.KindOther || body.ID != "wait-11111111-2222-3333-4444-555555555555" {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
		for _, absent := range []string{`"askedAt"`, `"questions"`} {
			if strings.Contains(rr.Body.String(), absent) {
				t.Errorf("a wait with no question carries %s: %s", absent, rr.Body.String())
			}
		}
	})
}

func TestPendingQuestionPermissionParityWithTranscripts(t *testing.T) {
	for _, tc := range []struct {
		name, key, method, path string
		want                    int
	}{
		{"no credential", "", "GET", "/api/v1/agents/alpha/pending-question", http.StatusUnauthorized},
		{"transcripts:read on the Agent", "reader-key", "GET", "/api/v1/agents/alpha/pending-question", http.StatusOK},
		{"transcripts:read on another Agent", "reader-key", "GET", "/api/v1/agents/beta/pending-question", http.StatusForbidden},
		{"logs and exec do not grant it", "logs-key", "GET", "/api/v1/agents/alpha/pending-question", http.StatusForbidden},
		{"the answer route is not a read", "reader-key", "GET", "/api/v1/agents/alpha/pending-question/answer", http.StatusForbidden},
		{"seeing the question does not grant answering it", "reader-key", "POST", "/api/v1/agents/alpha/pending-question/answer", http.StatusForbidden},
		{"another subpath is not delegated", "logs-key", "POST", "/api/v1/agents/alpha/pending-question/other", http.StatusForbidden},
		{"a write is not delegated", "reader-key", "POST", "/api/v1/agents/alpha/pending-question", http.StatusForbidden},
		{"administrator", subagentTestKey, "GET", "/api/v1/agents/alpha/pending-question", http.StatusOK},
		{"administrator on another Agent", subagentTestKey, "GET", "/api/v1/agents/beta/pending-question", http.StatusOK},
		{"administrator cannot write through it", subagentTestKey, "POST", "/api/v1/agents/alpha/pending-question", http.StatusMethodNotAllowed},
		{"the answer route is a POST only", subagentTestKey, "GET", "/api/v1/agents/alpha/pending-question/answer", http.StatusNotFound},
		{"another subpath is not a route", subagentTestKey, "POST", "/api/v1/agents/alpha/pending-question/other", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{stdout: sampleQuestionDoc}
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
			if strings.Contains(rr.Body.String(), questionCanary) != (tc.want == http.StatusOK) {
				t.Fatalf("question text in a %d body: %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestPendingQuestionRuntimeGatingAndPodState(t *testing.T) {
	noTailer := subagentPod("alpha", "uid-1")
	noTailer.Spec.InitContainers = nil
	noTailer.Status.InitContainerStatuses = nil
	tailerDown := subagentPod("alpha", "uid-1")
	tailerDown.Status.InitContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	pending := subagentPod("alpha", "uid-1")
	pending.Status.Phase = corev1.PodPending

	for _, tc := range []struct {
		name     string
		objs     []client.Object
		path     string
		noExec   bool
		want     int
		wantCode string
	}{
		{"unknown agent", nil, "/api/v1/agents/alpha/pending-question", false, http.StatusNotFound, "not_found"},
		{"hermes is not reported", []client.Object{subagentAgent("alpha", "hermes"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/pending-question", false, http.StatusOK, ""},
		{"codex with no pod", []client.Object{subagentAgent("alpha", "codex")}, "/api/v1/agents/alpha/pending-question", false, http.StatusConflict, "agent_not_running"},
		{"an unknown runtime is not reported", []client.Object{subagentAgent("alpha", "future-runtime"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/pending-question", false, http.StatusOK, ""},
		{"no pod", []client.Object{subagentAgent("alpha", "claude-code")}, "/api/v1/agents/alpha/pending-question", false, http.StatusConflict, "agent_not_running"},
		{"pod not running", []client.Object{subagentAgent("alpha", "claude-code"), pending}, "/api/v1/agents/alpha/pending-question", false, http.StatusConflict, "agent_not_running"},
		{"no tailer", []client.Object{subagentAgent("alpha", "claude-code"), noTailer}, "/api/v1/agents/alpha/pending-question", false, http.StatusConflict, "pending_question_reader_absent"},
		{"tailer restarting", []client.Object{subagentAgent("alpha", "claude-code"), tailerDown}, "/api/v1/agents/alpha/pending-question", false, http.StatusServiceUnavailable, "pending_question_reader_unavailable"},
		{"exec not configured", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/pending-question", true, http.StatusServiceUnavailable, "service_unavailable"},
		{"trailing slash", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/pending-question/", false, http.StatusNotFound, "not_found"},
		{"bad stream value", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/pending-question?stream=yes", false, http.StatusBadRequest, "invalid_stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{stdout: sampleQuestionDoc}
			if tc.noExec {
				exec = nil
			}
			_, h := subagentServer(t, exec, tc.objs...)
			rr := subagentGet(h, subagentTestKey, tc.path)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("body %s, want code %s", rr.Body.String(), tc.wantCode)
			}
			if strings.Contains(tc.name, "not reported") {
				if strings.TrimSpace(rr.Body.String()) != `{"supported":false,"reason":"not_reported_by_runtime"}` {
					t.Fatalf("unsupported body = %s", rr.Body.String())
				}
			}
			if tc.name == "tailer restarting" && rr.Header().Get("Retry-After") == "" {
				t.Error("no Retry-After while the tailer restarts")
			}
			if exec != nil && exec.count() != 0 {
				t.Fatal("the pod was read for a request that stops before it")
			}
		})
	}
}

func TestPendingQuestionErrorMapping(t *testing.T) {
	private := "PRIVATE " + questionCanary
	for _, tc := range []struct {
		name     string
		stdout   string
		stderr   string
		err      error
		want     int
		wantCode string
	}{
		{"reader internal", `{"error":"internal"}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"reader refused its arguments", `{"error":"invalid_arguments"}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"an error code the reader does not have", `{"error":"` + private + `"}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"garbage", "Traceback: " + private, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"empty output", "", "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"unknown field", `{"pending":false,"secret":"` + private + `"}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"trailing data", noQuestionDoc + `{"pending":false}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"kind other carrying questions", strings.Replace(sampleQuestionDoc, `"kind":"question"`, `"kind":"other"`, 1), "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"a question while nothing is pending", strings.Replace(sampleQuestionDoc, `"pending":true`, `"pending":false`, 1), "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"an id the reader would not write", strings.Replace(sampleQuestionDoc, `toolu_01SyntheticAsk`, `../../etc/passwd`, 1), "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"kind other with an id the reader would not write", `{"pending":true,"id":"wait/../x","kind":"other","questions":[]}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"an unknown kind", `{"pending":true,"id":"wait-x","kind":"permission","questions":[]}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"no questions", `{"pending":true,"id":"toolu_x","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[]}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"an over-long question", `{"pending":true,"id":"toolu_x","kind":"question","askedAt":"2026-12-19T09:12:00.000Z","questions":[{"text":"` + strings.Repeat("x", pendingquestion.MaxTextRunes+1) + `","options":[],"multiSelect":false}]}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
		{"exec failed with stderr", "", "python3: " + private, errors.New("command terminated with exit code 1"), http.StatusBadGateway, "pending_question_read_failed"},
		{"exec timed out", "", "", context.DeadlineExceeded, http.StatusGatewayTimeout, "pending_question_read_timeout"},
		{"oversized output", `{"pending":false` + strings.Repeat(" ", subagentStdoutMax) + `}`, "", nil, http.StatusBadGateway, "pending_question_read_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{stdout: tc.stdout, stderr: tc.stderr, err: tc.err}
			_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
			if rr.Code != tc.want || !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("got %d %s, want %d %s", rr.Code, rr.Body.String(), tc.want, tc.wantCode)
			}
			if strings.Contains(rr.Body.String(), "PRIVATE") || strings.Contains(rr.Body.String(), questionCanary) {
				t.Fatal("reader output or stderr reached the caller")
			}
		})
	}
}

func TestPendingQuestionExecTimeoutIsEnforced(t *testing.T) {
	old := subagentExecTimeout
	subagentExecTimeout = 50 * time.Millisecond
	t.Cleanup(func() { subagentExecTimeout = old })
	exec := &fakeSubagentExec{gate: make(chan struct{})} // never opens
	_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
}

func TestPendingQuestionCacheIsShortPodScopedAndSeparate(t *testing.T) {
	exec := &fakeSubagentExec{respond: func(argv []string) string {
		if argv[4] == "question" {
			return sampleQuestionDoc
		}
		return sampleListDoc
	}}
	s, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	for i := 0; i < 3; i++ {
		if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK {
			t.Fatalf("status %d", rr.Code)
		}
	}
	if exec.count() != 1 {
		t.Fatalf("execs = %d, want 1 within the cache window", exec.count())
	}

	// The subagent list has its own entry: neither endpoint serves the
	// other's document.
	rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"subagents":[`) || exec.count() != 2 {
		t.Fatalf("subagent list after a cached question: %d %s (execs %d)", rr.Code, rr.Body.String(), exec.count())
	}
	rr = subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
	if !strings.Contains(rr.Body.String(), `"pending":true`) || exec.count() != 2 {
		t.Fatalf("question after a cached list: %s (execs %d)", rr.Body.String(), exec.count())
	}

	// A failed or invalid read is not cached.
	expireSubagentCache(s)
	exec.respond = func([]string) string { return `{"error":"internal"}` }
	subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
	exec.respond = func([]string) string { return noQuestionDoc }
	if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pending":false`) {
		t.Fatalf("after a failed read: %d %s", rr.Code, rr.Body.String())
	}

	// A replacement pod never sees the old pod's question.
	execs := exec.count()
	pod := &corev1.Pod{}
	if err := s.K8sClient.Get(context.Background(), types.NamespacedName{Name: "agent-alpha", Namespace: "kyber-system"}, pod); err != nil {
		t.Fatal(err)
	}
	if err := s.K8sClient.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	if err := s.K8sClient.Create(context.Background(), subagentPod("alpha", "uid-2")); err != nil {
		t.Fatal(err)
	}
	subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
	if exec.count() != execs+1 {
		t.Fatalf("execs = %d, want a fresh read for the new pod", exec.count()-execs)
	}
}

// The question goes to the caller and nowhere else: not the server log, not
// the audit trail, not the Agent resource and not a Kubernetes Event.
func TestPendingQuestionTextStaysOutOfLogsAuditAndKubernetes(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	exec := &fakeSubagentExec{stdout: sampleQuestionDoc}
	s, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	agentBefore := &kyberv1.Agent{}
	key := types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}
	if err := s.K8sClient.Get(context.Background(), key, agentBefore); err != nil {
		t.Fatal(err)
	}

	// A successful read, a read whose output is refused, one whose error
	// code is not the reader's, and one that fails with stderr.
	if rr := subagentGet(h, "reader-key", "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), questionCanary) {
		t.Fatalf("read: %d %s", rr.Code, rr.Body.String())
	}
	for _, bad := range []string{
		strings.Replace(sampleQuestionDoc, `"kind":"question"`, `"kind":"other"`, 1),
		sampleQuestionDoc + `{"extra":"` + questionCanary + `"}`,
		`{"pending":true,"surprise":"` + questionCanary + `"}`,
		`{"error":"` + questionCanary + `"}`,
		sampleQuestionDoc[:len(sampleQuestionDoc)-40],
	} {
		expireSubagentCache(s)
		exec.stdout = bad
		if rr := subagentGet(h, "reader-key", "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusBadGateway || strings.Contains(rr.Body.String(), questionCanary) {
			t.Fatalf("refused output: %d %s", rr.Code, rr.Body.String())
		}
	}
	// A failed exec: its stderr is not logged for this reader.
	expireSubagentCache(s)
	exec.stdout, exec.stderr, exec.err = "", "python3: "+questionCanary, errors.New("command terminated with exit code 1")
	if rr := subagentGet(h, "reader-key", "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusBadGateway {
		t.Fatalf("failed exec: %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(logs.String(), `"stderr_bytes":`) {
		t.Fatalf("the failed exec was not logged: %s", logs.String())
	}
	// A denied read is audited too.
	subagentGet(h, "logs-key", "/api/v1/agents/alpha/pending-question")

	if !strings.Contains(logs.String(), `"agent":"alpha"`) {
		t.Fatalf("the refused reads were not logged at all, so this test proves nothing: %s", logs.String())
	}
	if strings.Contains(logs.String(), questionCanary) {
		t.Fatalf("question text in the server log:\n%s", logs.String())
	}

	records := s.SecurityAudit.(*testutil.SecurityAudit).Records()
	seen := 0
	for _, rec := range records {
		if rec.Event.Action == string(ScopeTranscriptsRead) {
			seen++
		}
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(questionCanary)) {
			t.Fatalf("question text in an audit record: %s", b)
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
		t.Fatal("reading the pending question changed the Agent resource")
	}
	events := &corev1.EventList{}
	if err := s.K8sClient.List(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	if len(events.Items) != 0 {
		t.Fatalf("reading the pending question wrote %d Events", len(events.Items))
	}
}

// --- stream ------------------------------------------------------------------

func TestPendingQuestionStream(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	fake := &streamFake{respond: constant(noQuestionDoc)}
	s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))

	st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")
	for header, want := range map[string]string{
		"Content-Type":           "application/x-ndjson",
		"Cache-Control":          "private, no-store, no-transform",
		"X-Accel-Buffering":      "no",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := st.resp.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}

	// The first line is the snapshot: the plain body plus "type".
	first := st.next(t)
	if first["type"] != "snapshot" || first["observedAt"] == "" || first["pending"] != false || first["supported"] != true {
		t.Fatalf("first line = %v", first)
	}
	expireSubagentCache(s)
	plain := subagentGet(srv.Config.Handler, subagentTestKey, "/api/v1/agents/alpha/pending-question")
	var plainBody map[string]any
	if err := json.Unmarshal(plain.Body.Bytes(), &plainBody); err != nil {
		t.Fatal(err)
	}
	delete(first, "type")
	delete(first, "observedAt")
	delete(plainBody, "observedAt")
	if !reflect.DeepEqual(first, plainBody) {
		t.Fatalf("snapshot %v differs from the plain body %v", first, plainBody)
	}

	// Unchanged: the pod is re-read, but only heartbeats are sent.
	execs := fake.count()
	for i := 0; i < 3; i++ {
		expireSubagentCache(s)
		if line := st.next(t); line["type"] != "heartbeat" || line["observedAt"] == "" {
			t.Fatalf("an unchanged document sent %v", line)
		}
	}
	if fake.count() <= execs {
		t.Fatal("the stream stopped reading the pod")
	}

	// The harness asks: a new snapshot carrying the question.
	fake.set(constant(sampleQuestionDoc))
	expireSubagentCache(s)
	asked := st.nextNot(t, "heartbeat")
	questions, _ := asked["questions"].([]any)
	if asked["type"] != "snapshot" || asked["pending"] != true || asked["id"] != "toolu_01SyntheticAsk" || len(questions) != 2 {
		t.Fatalf("question line = %v", asked)
	}

	// A failed read is an error line and the stream stays open.
	fake.set(func([]string) (string, error) { return "", errors.New("exec failed: PRIVATE") })
	expireSubagentCache(s)
	failed := st.nextNot(t, "heartbeat")
	detail, _ := failed["error"].(map[string]any)
	if failed["type"] != "error" || detail["code"] != "pending_question_read_failed" || detail["message"] == "" || strings.Contains(detail["message"].(string), "PRIVATE") {
		t.Fatalf("failure line = %v", failed)
	}

	// The next good read is sent even though the question has not changed:
	// a client stops showing it at the error line.
	fake.set(constant(sampleQuestionDoc))
	for {
		expireSubagentCache(s)
		line := st.next(t)
		if line["type"] == "end" {
			t.Fatalf("a failed read ended the stream: %v", line)
		}
		if line["type"] == "snapshot" {
			if line["pending"] != true || line["id"] != "toolu_01SyntheticAsk" {
				t.Fatalf("line after the failure = %v", line)
			}
			break
		}
	}

	// The operator answers: a snapshot with nothing pending.
	fake.set(constant(noQuestionDoc))
	for {
		expireSubagentCache(s)
		line := st.next(t)
		if line["type"] == "end" {
			t.Fatalf("a failed read ended the stream: %v", line)
		}
		if line["type"] == "snapshot" {
			if line["pending"] != false {
				t.Fatalf("answered line = %v", line)
			}
			break
		}
	}

	// A timed-out read is also transient.
	fake.set(func([]string) (string, error) { return "", context.DeadlineExceeded })
	for {
		expireSubagentCache(s)
		line := st.next(t)
		if line["type"] == "error" {
			if line["error"].(map[string]any)["code"] != "pending_question_read_timeout" {
				t.Fatalf("timeout line = %v", line)
			}
			break
		}
	}
	st.cancel()
	waitFor(t, func() bool { return s.subagentReads.openStreams("alpha\x00question") == 0 })
}

func TestPendingQuestionStreamEndReasons(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, s *Server)
		reason string
	}{
		{"the pod is deleted", func(t *testing.T, s *Server) {
			if err := s.K8sClient.Delete(ctx, agentPod(t, s)); err != nil {
				t.Fatal(err)
			}
		}, "agent_not_running"},
		{"the pod is replaced", func(t *testing.T, s *Server) {
			if err := s.K8sClient.Delete(ctx, agentPod(t, s)); err != nil {
				t.Fatal(err)
			}
			if err := s.K8sClient.Create(ctx, subagentPod("alpha", "uid-2")); err != nil {
				t.Fatal(err)
			}
		}, "pod_replaced"},
		{"the tailer is removed", func(t *testing.T, s *Server) {
			pod := agentPod(t, s)
			pod.Spec.InitContainers = nil
			if err := s.K8sClient.Update(ctx, pod); err != nil {
				t.Fatal(err)
			}
		}, "pending_question_reader_absent"},
		{"the agent is deleted", func(t *testing.T, s *Server) {
			agent := &kyberv1.Agent{}
			if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}, agent); err != nil {
				t.Fatal(err)
			}
			if err := s.K8sClient.Delete(ctx, agent); err != nil {
				t.Fatal(err)
			}
		}, "agent_not_found"},
		{"the runtime changes to one that is not read", func(t *testing.T, s *Server) {
			agent := &kyberv1.Agent{}
			if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}, agent); err != nil {
				t.Fatal(err)
			}
			agent.Spec.Runtime = "hermes"
			if err := s.K8sClient.Update(ctx, agent); err != nil {
				t.Fatal(err)
			}
		}, "runtime_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastSubagentStreams(t, time.Minute)
			fake := &streamFake{respond: constant(sampleQuestionDoc)}
			s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")
			if line := st.next(t); line["type"] != "snapshot" {
				t.Fatalf("first line = %v", line)
			}
			tc.change(t, s)
			end := st.nextNot(t, "heartbeat")
			if end["type"] != "end" || end["reason"] != tc.reason {
				t.Fatalf("end = %v, want reason %s", end, tc.reason)
			}
			if _, has := end["nextCursor"]; has {
				t.Fatalf("end line carries a cursor: %v", end)
			}
			st.expectClosed(t)
			waitFor(t, func() bool { return s.subagentReads.openStreams("alpha\x00question") == 0 })
		})
	}

	t.Run("max duration", func(t *testing.T) {
		fastSubagentStreams(t, 60*time.Millisecond)
		fake := &streamFake{respond: constant(noQuestionDoc)}
		_, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")
		for {
			if line := st.next(t); line["type"] == "end" {
				if line["reason"] != "max_duration" {
					t.Fatalf("end = %v", line)
				}
				break
			}
		}
		st.expectClosed(t)
	})
}

func TestPendingQuestionStreamCapAndDisconnect(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	subagentStreamTiming.heartbeat = time.Hour
	fake := &streamFake{respond: func(argv []string) (string, error) {
		if argv[4] == "question" {
			return sampleQuestionDoc, nil
		}
		return sampleListDoc, nil
	}}
	s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	open := make([]*ndjsonStream, 0, subagentStreamLimit)
	for i := 0; i < subagentStreamLimit; i++ {
		open = append(open, dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1"))
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/agents/alpha/pending-question?stream=1", nil)
	req.Header.Set("Authorization", "Bearer "+subagentTestKey)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), `"code":"pending_question_stream_limit"`) || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("over the cap: %d %s", resp.StatusCode, body)
	}

	// The cap is this endpoint's own: subagent streams and plain reads go on.
	dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents?stream=1").cancel()
	if rr := subagentGet(srv.Config.Handler, subagentTestKey, "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK {
		t.Fatalf("plain read under a full stream cap: %d", rr.Code)
	}

	// A client that leaves frees its slot.
	open[0].cancel()
	waitFor(t, func() bool { return s.subagentReads.openStreams("alpha\x00question") == subagentStreamLimit-1 })
	dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")

	t.Run("a disconnect during an exec cancels it", func(t *testing.T) {
		fastSubagentStreams(t, time.Minute)
		fake := &streamFake{respond: constant(sampleQuestionDoc), gate: make(chan struct{})} // never opens
		s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")
		waitFor(t, func() bool { return fake.active.Load() == 1 })
		st.cancel()
		waitFor(t, func() bool {
			return s.subagentReads.openStreams("alpha\x00question") == 0 && fake.active.Load() == 0 && s.subagentReads.inFlight() == 0
		})
	})
}

func TestPendingQuestionStreamIsAuditedOnce(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	subagentStreamTiming.heartbeat = 2 * time.Millisecond
	fake := &streamFake{respond: constant(sampleQuestionDoc)}
	s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	auditRecords := func() map[string]int {
		phases := map[string]int{}
		for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
			if rec.Event.Action == string(ScopeTranscriptsRead) {
				phases[rec.Event.Phase]++
			}
			if b, _ := json.Marshal(rec); bytes.Contains(b, []byte(questionCanary)) {
				t.Errorf("question text in an audit record: %s", b)
			}
		}
		return phases
	}
	st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")
	for i := 0; i < 50; i++ {
		st.next(t)
		expireSubagentCache(s)
	}
	if fake.count() < 2 {
		t.Fatalf("only %d reads during the stream", fake.count())
	}
	st.cancel()
	waitFor(t, func() bool { return auditRecords()["completion"] == 1 })
	time.Sleep(50 * time.Millisecond)
	if got := auditRecords(); !reflect.DeepEqual(got, map[string]int{"authorization": 1, "completion": 1}) {
		t.Fatalf("audit records for one stream = %v, want one authorization and one completion", got)
	}
}

func TestPendingQuestionStreamPreconditions(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	for _, tc := range []struct {
		name     string
		objs     []client.Object
		want     int
		wantBody string
		wantCode string
	}{
		{"unsupported runtime answers plain JSON", []client.Object{subagentAgent("alpha", "hermes"), subagentPod("alpha", "uid-1")},
			http.StatusOK, `{"supported":false,"reason":"not_reported_by_runtime"}`, ""},
		{"no pod is a plain error", []client.Object{subagentAgent("alpha", "claude-code")}, http.StatusConflict, "", "agent_not_running"},
		{"unknown agent is a plain error", nil, http.StatusNotFound, "", "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &streamFake{respond: constant(sampleQuestionDoc)}
			s, _ := subagentServer(t, nil, tc.objs...)
			s.SubagentExec = fake.exec
			rr := subagentGet(s.BuildHandler(), subagentTestKey, "/api/v1/agents/alpha/pending-question?stream=1")
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("Content-Type %q: answered as a stream", ct)
			}
			if tc.wantBody != "" && strings.TrimSpace(rr.Body.String()) != tc.wantBody {
				t.Fatalf("body %s", rr.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("body %s, want %s", rr.Body.String(), tc.wantCode)
			}
			if fake.count() != 0 {
				t.Fatal("the pod was read")
			}
		})
	}

	t.Run("denied before any read", func(t *testing.T) {
		fake := &streamFake{respond: constant(sampleQuestionDoc)}
		s, _ := subagentServer(t, nil, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		s.SubagentExec = fake.exec
		h := s.BuildHandler()
		for _, key := range []string{"logs-key", ""} {
			rr := subagentGet(h, key, "/api/v1/agents/alpha/pending-question?stream=1")
			if rr.Code != http.StatusForbidden && rr.Code != http.StatusUnauthorized {
				t.Fatalf("key %q: %d", key, rr.Code)
			}
		}
		if fake.count() != 0 {
			t.Fatal("the pod was read for a denied stream")
		}
	})
}
