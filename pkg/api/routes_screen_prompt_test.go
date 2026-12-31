package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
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

// These tests reuse the pending-question fixtures: a screen prompt is served
// and answered through the same two routes.

// promptCanary is in every part of the sample prompt a control plane could
// leak: its title, its detail and a label.
const promptCanary = "CANARY-screen-5d1e"

const (
	screenPromptID   = "screen-0123456789abcdef"
	samplePromptLine = `{"pending": true, "id": "` + screenPromptID + `", "title": "Trust this folder? ` + promptCanary + `", "detail": "/tmp/newproj ` + promptCanary + `\nFiles here can run code.", "options": ["No, exit ` + promptCanary + `", "Yes, I trust this folder"], "cursor": 0}` + "\n"
	noPromptLine     = `{"pending": false}` + "\n"
	otherWaitDoc     = `{"pending":true,"id":"wait-11111111-2222-3333-4444-555555555555","kind":"other","questions":[]}`
	promptAnswerBody = `{"id":"` + screenPromptID + `","answers":[{"index":0,"option":1}]}`
)

type screenExecCall struct {
	pod, mode, runtime, stdin string
	deadline                  bool
}

// fakeScreenExec is the in-pod script kyber-screen-prompt. reads answers the
// n-th `read` (the last repeats); the answer fields answer every `answer`.
type fakeScreenExec struct {
	mu           sync.Mutex
	calls        []screenExecCall
	reads        []string
	readStderr   string
	readErr      error
	answer       string
	answerStderr string
	answerErr    error
	gate         chan struct{} // when set, a read waits for it
}

func (f *fakeScreenExec) exec(ctx context.Context, pod, mode, runtimeID string, stdin io.Reader) ([]byte, []byte, error) {
	body, _ := io.ReadAll(stdin)
	_, hasDeadline := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, screenExecCall{pod: pod, mode: mode, runtime: runtimeID, stdin: string(body), deadline: hasDeadline})
	n := 0
	for _, call := range f.calls {
		if call.mode == screenPromptModeRead {
			n++
		}
	}
	f.mu.Unlock()
	if mode == screenPromptModeAnswer {
		return []byte(f.answer), []byte(f.answerStderr), f.answerErr
	}
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	out := ""
	if len(f.reads) > 0 {
		out = f.reads[min(n, len(f.reads))-1]
	}
	return []byte(out), []byte(f.readStderr), f.readErr
}

func (f *fakeScreenExec) count(mode string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if call.mode == mode {
			n++
		}
	}
	return n
}

// promptServer is answerServer plus the screen script fake and "both-key",
// which holds transcripts:read and agents:exec on alpha. "reader-key" holds
// transcripts:read only; "logs-key" agents:exec without transcripts:read.
func promptServer(t *testing.T, reader *fakeSubagentExec, screen *fakeScreenExec, objs ...client.Object) (*Server, *fakeAnswerExec, http.Handler) {
	t.Helper()
	question := &fakeAnswerExec{stdout: "sent"}
	base, _ := answerServer(t, reader, question, objs...)
	s := &Server{
		SecurityAudit:     testutil.NewSecurityAudit(),
		APIKey:            base.APIKey,
		Namespace:         base.Namespace,
		K8sClient:         base.K8sClient,
		SubagentExec:      base.SubagentExec,
		PendingAnswerExec: base.PendingAnswerExec,
		Callers: append(append([]ScopedCaller(nil), base.Callers...),
			ScopedCaller{Name: "both", Key: "both-key", PrincipalID: "principal_both", TenantID: "tenant_fixture", CredentialID: "credential_both", CredentialGeneration: 1, Scopes: []string{"transcripts:read", "agents:exec"}, AgentResources: []string{"kyber-system/alpha"}}),
	}
	if screen != nil {
		s.ScreenPromptExec = screen.exec
	}
	return s, question, s.BuildHandler()
}

func claudeAlpha() []client.Object {
	return []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}
}

func exitCode(code int) error { return utilexec.CodeExitError{Err: errors.New("exit"), Code: code} }

// --- read ------------------------------------------------------------------------

func TestScreenPromptIsServedOnlyToCallersWhoAlsoHoldExec(t *testing.T) {
	reader := &fakeSubagentExec{stdout: noQuestionDoc}
	screen := &fakeScreenExec{reads: []string{samplePromptLine}}
	_, _, h := promptServer(t, reader, screen, claudeAlpha()...)
	const path = "/api/v1/agents/alpha/pending-question"

	// transcripts:read alone: exactly the reader's answer, and the screen is
	// not read at all.
	rr := subagentGet(h, "reader-key", path)
	if body := decodePendingQuestionBody(t, rr.Body.Bytes()); rr.Code != http.StatusOK || body.Pending || strings.Contains(rr.Body.String(), promptCanary) {
		t.Fatalf("transcripts:read alone: %d %s", rr.Code, rr.Body.String())
	}
	if screen.count(screenPromptModeRead) != 0 {
		t.Fatal("the screen was read for a caller without agents:exec")
	}

	// Both scopes: the prompt, as one question.
	rr = subagentGet(h, "both-key", path)
	if rr.Code != http.StatusOK {
		t.Fatalf("both scopes: %d %s", rr.Code, rr.Body.String())
	}
	body := decodePendingQuestionBody(t, rr.Body.Bytes())
	if !body.Pending || body.Kind != "prompt" || body.ID != screenPromptID || body.AskedAt != "" || len(body.Questions) != 1 || body.ObservedAt == "" {
		t.Fatalf("document = %s", rr.Body.String())
	}
	q := body.Questions[0]
	if q.Index != 0 || q.Text != "Trust this folder? "+promptCanary || q.Detail != "/tmp/newproj "+promptCanary+"\nFiles here can run code." ||
		q.MultiSelect || len(q.Options) != 2 || q.Options[0].Label != "No, exit "+promptCanary || q.Options[1].Label != "Yes, I trust this folder" {
		t.Fatalf("question = %+v", q)
	}
	for _, part := range []string{`"kind":"prompt"`, `"detail":"/tmp/newproj`, `{"label":"Yes, I trust this folder"}`, `"multiSelect":false`} {
		if !strings.Contains(rr.Body.String(), part) {
			t.Errorf("body lacks %s: %s", part, rr.Body.String())
		}
	}
	if strings.Contains(rr.Body.String(), `"cursor"`) || strings.Contains(rr.Body.String(), `"askedAt"`) {
		t.Errorf("body carries a field a prompt does not have: %s", rr.Body.String())
	}
	// The whole exec is chosen by the control plane.
	call := screen.calls[0]
	if call.pod != "agent-alpha" || call.mode != "read" || call.runtime != "claude-code" || call.stdin != "" || !call.deadline {
		t.Fatalf("screen exec = %+v", call)
	}

	// Within the cache window: the merged document is served again to a
	// caller with both scopes (the administrator), without another exec, and
	// NEVER to the caller with transcripts:read alone.
	if rr := subagentGet(h, subagentTestKey, path); !strings.Contains(rr.Body.String(), `"kind":"prompt"`) {
		t.Fatalf("administrator: %s", rr.Body.String())
	}
	if rr := subagentGet(h, "reader-key", path); strings.Contains(rr.Body.String(), promptCanary) || strings.Contains(rr.Body.String(), `"pending":true`) {
		t.Fatalf("the merged document reached a caller without agents:exec: %s", rr.Body.String())
	}
	if screen.count(screenPromptModeRead) != 1 || reader.count() != 2 {
		t.Fatalf("screen reads = %d (want 1), reader runs = %d (want 2: one per cache entry)", screen.count(screenPromptModeRead), reader.count())
	}
	// agents:exec without transcripts:read does not open the route.
	if rr := subagentGet(h, "logs-key", path); rr.Code != http.StatusForbidden {
		t.Fatalf("agents:exec alone: %d", rr.Code)
	}
}

func TestScreenPromptMergeRules(t *testing.T) {
	stopped := subagentAgent("alpha", "claude-code")
	stopped.Status.Phase = kyberv1.AgentPhaseNeedsAuth
	for _, tc := range []struct {
		name      string
		objs      []client.Object
		reader    string
		reads     []string
		readErr   error
		stderr    string
		wantKind  string // "" for nothing pending
		wantReads int
	}{
		{name: "nothing in the files, a prompt on screen", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{samplePromptLine}, wantKind: "prompt", wantReads: 1},
		{name: "nothing in the files, nothing on screen", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{noPromptLine}, wantReads: 1},
		{name: "a wait that cannot be read, a prompt on screen", objs: claudeAlpha(), reader: otherWaitDoc, reads: []string{samplePromptLine}, wantKind: "prompt", wantReads: 1},
		{name: "a wait that cannot be read, nothing on screen", objs: claudeAlpha(), reader: otherWaitDoc, reads: []string{noPromptLine}, wantKind: "other", wantReads: 1},
		{name: "a question in the files: the screen is not read", objs: claudeAlpha(), reader: answerSingleDoc, reads: []string{samplePromptLine}, wantKind: "question"},
		// Any failure keeps the reader's own answer; the read never fails for it.
		{name: "the script fails", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{samplePromptLine}, readErr: exitCode(1), stderr: "Traceback " + promptCanary, wantReads: 1},
		{name: "not JSON", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{"sent\n"}, wantReads: 1},
		{name: "an unknown field", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, `"cursor"`, `"extra": 1, "cursor"`, 1)}, wantReads: 1},
		{name: "two documents", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{samplePromptLine + samplePromptLine}, wantReads: 1},
		{name: "one option", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, `, "Yes, I trust this folder"`, "", 1)}, wantReads: 1},
		{name: "a question's id", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, screenPromptID, "toolu_01SyntheticAsk", 1)}, wantReads: 1},
		{name: "no cursor", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, `, "cursor": 0`, "", 1)}, wantReads: 1},
		{name: "cursor past the options", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, `"cursor": 0`, `"cursor": 2`, 1)}, wantReads: 1},
		{name: "not pending with a title", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{`{"pending": false, "title": "x"}`}, wantReads: 1},
		// Text the script cannot have written.
		{name: "an escape character in the title", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "Trust this", `Trust \u001b[31mthis`, 1)}, wantReads: 1},
		{name: "a newline in the title", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "Trust this", `Trust\nthis`, 1)}, wantReads: 1},
		{name: "a newline in a label", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "No, exit", `No,\nexit`, 1)}, wantReads: 1},
		{name: "a carriage return in a label", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "Yes, I", `Yes,\rI`, 1)}, wantReads: 1},
		{name: "a tab in the detail", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "Files here", `Files\there`, 1)}, wantReads: 1},
		{name: "a C1 control in the detail", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "Files here", `Files\u009bhere`, 1)}, wantReads: 1},
		{name: "an empty paragraph in the detail", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, `\nFiles`, `\n\nFiles`, 1)}, wantReads: 1},
		{name: "a detail ending in a newline", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, `run code.`, `run code.\n`, 1)}, wantReads: 1},
		// The longest prompt the script can write, every character escaped
		// as a surrogate pair, fits.
		{name: "the largest prompt, all outside the BMP", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{largestPromptLine()}, wantKind: "prompt", wantReads: 1},
		{name: "oversized", objs: claudeAlpha(), reader: noQuestionDoc, reads: []string{strings.Replace(samplePromptLine, "Files here", strings.Repeat("x", screenPromptReadStdoutMax), 1)}, wantReads: 1},
		// Only a Running agent of a runtime that declares the feature.
		{name: "codex is not screen-read", objs: []client.Object{subagentAgent("alpha", "codex"), subagentPod("alpha", "uid-1")}, reader: noQuestionDoc, reads: []string{samplePromptLine}},
		{name: "an agent that is not Running", objs: []client.Object{stopped, subagentPod("alpha", "uid-1")}, reader: noQuestionDoc, reads: []string{samplePromptLine}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := &fakeScreenExec{reads: tc.reads, readErr: tc.readErr, readStderr: tc.stderr}
			_, _, h := promptServer(t, &fakeSubagentExec{stdout: tc.reader}, screen, tc.objs...)
			rr := subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question")
			if rr.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
			if body := decodePendingQuestionBody(t, rr.Body.Bytes()); body.Kind != tc.wantKind || body.Pending != (tc.wantKind != "") {
				t.Fatalf("document = %s, want kind %q", rr.Body.String(), tc.wantKind)
			}
			if got := screen.count(screenPromptModeRead); got != tc.wantReads {
				t.Fatalf("screen reads = %d, want %d", got, tc.wantReads)
			}
		})
	}
}

// largestPromptLine is the script's line for a title and a detail of 2000
// characters and eight labels of 200, as its JSON writes characters outside
// the BMP: twelve bytes each.
func largestPromptLine() string {
	astral := func(n int) string { return strings.Repeat(`\ud83d\ude00`, n) }
	labels := make([]string, 8)
	for i := range labels {
		labels[i] = `"` + astral(199) + string(rune('a'+i)) + `"`
	}
	return `{"pending": true, "id": "` + screenPromptID + `", "title": "` + astral(2000) + `", "detail": "` + astral(2000) + `", "options": [` + strings.Join(labels, ", ") + `], "cursor": 0}` + "\n"
}

// A screen read that is not the script's output is logged once per pod, not
// on every poll, and the screen goes on being read.
func TestScreenPromptInvalidReadIsLoggedOncePerPod(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	screen := &fakeScreenExec{reads: []string{"not a document", "not a document", "not a document", samplePromptLine}}
	s, _, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, claudeAlpha()...)
	for i := 0; i < 3; i++ {
		expireSubagentCache(s)
		if rr := subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pending":false`) {
			t.Fatalf("%d %s", rr.Code, rr.Body.String())
		}
	}
	if got := strings.Count(logs.String(), "invalid document"); got != 1 {
		t.Fatalf("logged %d times, want once: %s", got, logs.String())
	}
	expireSubagentCache(s)
	if rr := subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question"); !strings.Contains(rr.Body.String(), `"kind":"prompt"`) {
		t.Fatalf("the screen was not read again: %s", rr.Body.String())
	}
}

// An ordinary question answered: a viewer holding agents:exec reads through
// the merged cache entry, which must not go on showing the answered question.
func TestQuestionAnswerDropsTheMergedCacheEntry(t *testing.T) {
	screen := &fakeScreenExec{reads: []string{noPromptLine}}
	reader := readerSequence(answerSingleDoc, answerSingleDoc, noQuestionDoc)
	_, question, h := promptServer(t, reader, screen, claudeAlpha()...)
	const path = "/api/v1/agents/alpha/pending-question"
	if rr := subagentGet(h, "both-key", path); !strings.Contains(rr.Body.String(), `"kind":"question"`) {
		t.Fatalf("before: %s", rr.Body.String())
	}
	if rr := answerPost(h, "both-key", path+"/answer", answerSingleBody); errorCode(t, rr.Body.Bytes()) != "closed" || question.count() != 1 {
		t.Fatalf("answer: %d %s", rr.Code, rr.Body.String())
	}
	for _, key := range []string{"both-key", "reader-key"} {
		if rr := subagentGet(h, key, path); !strings.Contains(rr.Body.String(), `"pending":false`) {
			t.Fatalf("after, %s: %s", key, rr.Body.String())
		}
	}
}

// Every registered runtime: only the ones declaring screen-prompt are ever
// screen-read, whatever the caller holds.
func TestScreenPromptReadFollowsTheRuntimeRegistry(t *testing.T) {
	descriptors := runtimes.Descriptors()
	if len(descriptors) < 3 {
		t.Fatalf("expected every registered runtime, got %d", len(descriptors))
	}
	for _, d := range descriptors {
		t.Run(d.ID, func(t *testing.T) {
			screen := &fakeScreenExec{reads: []string{samplePromptLine}}
			_, _, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, subagentAgent("alpha", d.ID), subagentPod("alpha", "uid-1"))
			rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/pending-question")
			if rr.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
			}
			want := d.Supports(runtimes.ScreenPrompt)
			if got := screen.count(screenPromptModeRead) == 1; got != want {
				t.Fatalf("screen read = %v, want %v", got, want)
			}
			if got := strings.Contains(rr.Body.String(), `"kind":"prompt"`); got != want {
				t.Fatalf("prompt served = %v, want %v: %s", got, want, rr.Body.String())
			}
		})
	}
}

func TestScreenPromptReadTimeoutKeepsTheReadersAnswer(t *testing.T) {
	old := screenPromptReadTimeout
	screenPromptReadTimeout = 30 * time.Millisecond
	t.Cleanup(func() { screenPromptReadTimeout = old })
	screen := &fakeScreenExec{reads: []string{samplePromptLine}, gate: make(chan struct{})} // never opens
	_, _, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, claudeAlpha()...)
	rr := subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pending":false`) {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
}

// An image built before the script existed is asked once per pod, not on
// every poll, and is not logged each time.
func TestScreenPromptScriptAbsentIsRememberedPerPod(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	for name, tc := range map[string]struct {
		err    error
		stderr string
	}{
		"exit 127":             {exitCode(127), ""},
		"exit 126":             {exitCode(126), ""},
		"the launcher says so": {exitCode(1), "runuser: failed to execute /usr/local/bin/kyber-screen-prompt: No such file or directory\n"},
	} {
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			screen := &fakeScreenExec{readErr: tc.err, readStderr: tc.stderr}
			s, _, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, claudeAlpha()...)
			for i := 0; i < 4; i++ {
				expireSubagentCache(s)
				if rr := subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question"); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"pending":false`) {
					t.Fatalf("%d %s", rr.Code, rr.Body.String())
				}
			}
			if got := screen.count(screenPromptModeRead); got != 1 {
				t.Fatalf("screen reads = %d, want 1 for the pod", got)
			}
			if got := strings.Count(logs.String(), "no screen-prompt script"); got != 1 {
				t.Fatalf("logged %d times, want once: %s", got, logs.String())
			}
			// A replacement pod (a newer image, perhaps) is asked again.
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
			subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question")
			if got := screen.count(screenPromptModeRead); got != 2 {
				t.Fatalf("screen reads = %d, want 2 after the pod was replaced", got)
			}
		})
	}
	t.Run("another failure is not remembered", func(t *testing.T) {
		screen := &fakeScreenExec{readErr: exitCode(1)}
		s, _, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, claudeAlpha()...)
		for i := 0; i < 2; i++ {
			expireSubagentCache(s)
			subagentGet(h, "both-key", "/api/v1/agents/alpha/pending-question")
		}
		if got := screen.count(screenPromptModeRead); got != 2 {
			t.Fatalf("screen reads = %d, want 2", got)
		}
	})
}

func TestScreenPromptStream(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	fake := &streamFake{respond: constant(noQuestionDoc)}
	s, srv := streamServer(t, fake, claudeAlpha()...)
	screen := &fakeScreenExec{reads: []string{noPromptLine, samplePromptLine}}
	s.ScreenPromptExec = screen.exec

	// The administrator holds both scopes.
	st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/pending-question?stream=1")
	if first := st.next(t); first["type"] != "snapshot" || first["pending"] != false {
		t.Fatalf("first line = %v", first)
	}
	expireSubagentCache(s)
	line := st.nextNot(t, "heartbeat")
	if line["type"] != "snapshot" || line["kind"] != "prompt" || line["id"] != screenPromptID {
		t.Fatalf("after the prompt appeared: %v", line)
	}
	questions, _ := line["questions"].([]any)
	if len(questions) != 1 || questions[0].(map[string]any)["detail"] == "" {
		t.Fatalf("questions = %v", line["questions"])
	}
}

// What the screen shows goes to the caller and nowhere else.
func TestScreenPromptTextStaysOutOfLogsAuditAndKubernetes(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })

	reader := &fakeSubagentExec{stdout: noQuestionDoc}
	screen := &fakeScreenExec{reads: []string{samplePromptLine}, answer: "sent"}
	s, _, h := promptServer(t, reader, screen, claudeAlpha()...)
	agentBefore := &kyberv1.Agent{}
	key := types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}
	if err := s.K8sClient.Get(context.Background(), key, agentBefore); err != nil {
		t.Fatal(err)
	}

	const path = "/api/v1/agents/alpha/pending-question"
	if rr := subagentGet(h, "both-key", path); !strings.Contains(rr.Body.String(), promptCanary) {
		t.Fatalf("read: %d %s", rr.Code, rr.Body.String())
	}
	// Reads that are refused or fail, each quoting the screen.
	for _, bad := range []*fakeScreenExec{
		{reads: []string{samplePromptLine + `{"extra":"` + promptCanary + `"}`}},
		{reads: []string{`{"pending": true, "surprise": "` + promptCanary + `"}`}},
		{reads: []string{promptCanary}},
		{reads: []string{samplePromptLine}, readErr: errors.New("exit " + promptCanary), readStderr: "Traceback: " + promptCanary},
	} {
		expireSubagentCache(s)
		screen.mu.Lock()
		screen.reads, screen.readErr, screen.readStderr = bad.reads, bad.readErr, bad.readStderr
		screen.mu.Unlock()
		if rr := subagentGet(h, "both-key", path); rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), promptCanary) {
			t.Fatalf("refused output: %d %s", rr.Code, rr.Body.String())
		}
	}
	// Answers: every script result, each echoing the screen on both streams.
	var bodies []string
	for _, run := range []struct {
		stdout string
		err    error
		want   int
	}{
		{"sent", nil, 200}, {"partly_sent", nil, 200}, {"busy", nil, 409}, {"not_on_screen", nil, 409}, {"question_changed", nil, 409},
		{"unsupported", nil, 422}, {"failed", nil, 500}, {"screen: " + promptCanary, nil, 500}, {"", errors.New("exit " + promptCanary), 500},
		{"", utilexec.CodeExitError{Err: errors.New("exit " + promptCanary), Code: 127}, 501},
	} {
		expireSubagentCache(s)
		s.screenPromptAbsent = screenPromptAbsentPods{}
		screen.mu.Lock()
		screen.reads, screen.readErr, screen.readStderr = []string{samplePromptLine}, nil, ""
		screen.answer, screen.answerErr, screen.answerStderr = run.stdout, run.err, "Traceback: "+promptCanary
		screen.mu.Unlock()
		rr := answerPost(h, "both-key", path+"/answer", promptAnswerBody)
		if rr.Code != run.want {
			t.Fatalf("answer %q: status %d, want %d: %s", run.stdout, rr.Code, run.want, rr.Body.String())
		}
		bodies = append(bodies, rr.Body.String())
	}

	if !strings.Contains(logs.String(), `"agent":"alpha"`) || !strings.Contains(logs.String(), "screen prompt read") {
		t.Fatalf("nothing was logged, so this test proves nothing: %s", logs.String())
	}
	if strings.Contains(logs.String(), promptCanary) {
		t.Fatalf("screen text in the server log:\n%s", logs.String())
	}
	if all := strings.Join(bodies, "\n"); strings.Contains(all, promptCanary) {
		t.Fatalf("screen text in an answer response:\n%s", all)
	}
	seen := 0
	for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
		seen++
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(promptCanary)) {
			t.Fatalf("screen text in an audit record: %s", b)
		}
	}
	if seen == 0 {
		t.Fatal("no audit records were written, so this test proves nothing")
	}
	// Nothing read off the screen is in an argv: the script's is fixed.
	for _, call := range screen.calls {
		if strings.Contains(call.pod+call.mode+call.runtime, promptCanary) || (call.mode == screenPromptModeAnswer && strings.Contains(call.stdin, promptCanary)) {
			t.Fatalf("screen text in an exec call: %+v", call)
		}
	}
	agentAfter := &kyberv1.Agent{}
	if err := s.K8sClient.Get(context.Background(), key, agentAfter); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agentBefore, agentAfter) {
		t.Fatal("the Agent resource changed")
	}
	events := &corev1.EventList{}
	if err := s.K8sClient.List(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	if len(events.Items) != 0 {
		t.Fatalf("%d Events were written", len(events.Items))
	}
}

// --- answer ----------------------------------------------------------------------

func TestScreenPromptAnswerResults(t *testing.T) {
	const missing = "runuser: failed to execute /usr/local/bin/kyber-screen-prompt: No such file or directory\n"
	otherPrompt := strings.Replace(samplePromptLine, screenPromptID, "screen-fedcba9876543210", 1)
	for _, tc := range []struct {
		name string
		key  string
		body string
		// reads: the screen before the script, then the ones after it.
		reads  []string
		stdout string
		stderr string
		err    error

		wantStatus  int
		wantCode    string // error code, or the result of a 200
		wantRuns    int    // runs of `answer`
		wantStdin   string
		wantOutcome string
	}{
		// The fresh read decides whether the answer still fits.
		{name: "another prompt now", body: promptAnswerBody, reads: []string{otherPrompt}, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "no prompt now", body: promptAnswerBody, reads: []string{noPromptLine}, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "two answers", body: `{"id":"` + screenPromptID + `","answers":[{"index":0,"option":1},{"index":1,"option":0}]}`, reads: []string{samplePromptLine}, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "an index that is not 0", body: `{"id":"` + screenPromptID + `","answers":[{"index":1,"option":1}]}`, reads: []string{samplePromptLine}, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "option out of range", body: `{"id":"` + screenPromptID + `","answers":[{"index":0,"option":2}]}`, reads: []string{samplePromptLine}, wantStatus: 409, wantCode: "question_changed", wantOutcome: "failure"},
		{name: "free text", body: `{"id":"` + screenPromptID + `","answers":[{"index":0,"text":"yes please"}]}`, reads: []string{samplePromptLine}, wantStatus: 422, wantCode: "unsupported", wantOutcome: "failure"},
		{name: "several options", body: `{"id":"` + screenPromptID + `","answers":[{"index":0,"options":[0,1]}]}`, reads: []string{samplePromptLine}, wantStatus: 422, wantCode: "unsupported", wantOutcome: "failure"},

		// The script's tokens.
		{name: "sent and closed", body: promptAnswerBody, reads: []string{samplePromptLine, samplePromptLine, noPromptLine}, stdout: "sent\n", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantStdin: `{"id":"` + screenPromptID + `","option":1}`, wantOutcome: "success"},
		{name: "sent and another prompt follows", body: promptAnswerBody, reads: []string{samplePromptLine, otherPrompt}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and still open", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: " sent \n", wantStatus: 200, wantCode: "still_open", wantRuns: 1, wantOutcome: "success"},
		{name: "sent and the screen cannot be read", body: promptAnswerBody, reads: []string{samplePromptLine, "not a document"}, stdout: "sent", wantStatus: 200, wantCode: "unconfirmed", wantRuns: 1, wantOutcome: "success"},
		{name: "the first option", body: `{"id":"` + screenPromptID + `","answers":[{"index":0,"option":0}]}`, reads: []string{samplePromptLine, noPromptLine}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantStdin: `{"id":"` + screenPromptID + `","option":0}`, wantOutcome: "success"},
		{name: "partly sent", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "partly_sent", wantStatus: 200, wantCode: "partly_sent", wantRuns: 1, wantOutcome: "success"},
		{name: "busy", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "busy", wantStatus: 409, wantCode: "busy", wantRuns: 1, wantOutcome: "unknown"},
		{name: "not on screen", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "not_on_screen", wantStatus: 409, wantCode: "not_on_screen", wantRuns: 1, wantOutcome: "unknown"},
		{name: "changed under the script", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "question_changed", wantStatus: 409, wantCode: "question_changed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "restart in progress", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "session_restart_in_progress", wantStatus: 409, wantCode: "session_restart_in_progress", wantRuns: 1, wantOutcome: "unknown"},
		{name: "session absent", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "agent_session_absent", wantStatus: 409, wantCode: "agent_session_absent", wantRuns: 1, wantOutcome: "unknown"},
		{name: "an option above the cursor", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "unsupported", wantStatus: 422, wantCode: "unsupported", wantRuns: 1, wantOutcome: "unknown"},
		{name: "failed", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "failed", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "an unknown token", body: promptAnswerBody, reads: []string{samplePromptLine}, stdout: "interrupted", wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},
		{name: "script missing: exit 127", body: promptAnswerBody, reads: []string{samplePromptLine}, err: exitCode(127), wantStatus: 501, wantCode: "runtime_image_too_old", wantRuns: 1, wantOutcome: "unknown"},
		{name: "script missing: the launcher says so", body: promptAnswerBody, reads: []string{samplePromptLine}, stderr: missing, err: exitCode(1), wantStatus: 501, wantCode: "runtime_image_too_old", wantRuns: 1, wantOutcome: "unknown"},
		// The question answerer's name in stderr is not this script's.
		{name: "another script missing", body: promptAnswerBody, reads: []string{samplePromptLine}, stderr: strings.Replace(missing, "kyber-screen-prompt", "kyber-answer-question", 1), err: exitCode(1), wantStatus: 500, wantCode: "failed", wantRuns: 1, wantOutcome: "unknown"},

		// agents:exec is what answers; transcripts:read is not needed and not enough.
		{name: "agents:exec without transcripts:read", key: "logs-key", body: promptAnswerBody, reads: []string{samplePromptLine, noPromptLine}, stdout: "sent", wantStatus: 200, wantCode: "closed", wantRuns: 1, wantOutcome: "success"},
		{name: "transcripts:read alone", key: "reader-key", body: promptAnswerBody, reads: []string{samplePromptLine}, wantStatus: 403, wantCode: "forbidden"},
		{name: "lifecycle:write", key: "lifecycle-key", body: promptAnswerBody, reads: []string{samplePromptLine}, wantStatus: 403, wantCode: "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := &fakeScreenExec{reads: tc.reads, answer: tc.stdout, answerStderr: tc.stderr, answerErr: tc.err}
			s, question, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, claudeAlpha()...)
			key := tc.key
			if key == "" {
				key = "both-key"
			}
			rr := answerPost(h, key, "/api/v1/agents/alpha/pending-question/answer", tc.body)
			if rr.Code != tc.wantStatus || errorCode(t, rr.Body.Bytes()) != tc.wantCode {
				t.Fatalf("status %d code %q, want %d %q: %s", rr.Code, errorCode(t, rr.Body.Bytes()), tc.wantStatus, tc.wantCode, rr.Body.String())
			}
			if got := screen.count(screenPromptModeAnswer); got != tc.wantRuns {
				t.Fatalf("answer runs = %d, want %d", got, tc.wantRuns)
			}
			if question.count() != 0 {
				t.Fatal("the question answerer was run for a prompt")
			}
			if tc.wantOutcome != "" && answerOutcome(s) != tc.wantOutcome {
				t.Fatalf("audit outcome = %q, want %q", answerOutcome(s), tc.wantOutcome)
			}
			if tc.wantRuns == 0 {
				return
			}
			var call screenExecCall
			for _, c := range screen.calls {
				if c.mode == screenPromptModeAnswer {
					call = c
				}
			}
			if call.pod != "agent-alpha" || call.runtime != "claude-code" || !call.deadline {
				t.Fatalf("answer exec = %+v", call)
			}
			if tc.wantStdin != "" && call.stdin != tc.wantStdin {
				t.Fatalf("stdin = %s, want %s", call.stdin, tc.wantStdin)
			}
		})
	}
}

// A question in the files wins over the screen: its answer goes to the
// question answerer, and the screen script is not run at all.
func TestScreenPromptAnswerLeavesQuestionsToTheirAnswerer(t *testing.T) {
	screen := &fakeScreenExec{reads: []string{samplePromptLine}, answer: "sent"}
	_, question, h := promptServer(t, readerSequence(answerSingleDoc, noQuestionDoc), screen, claudeAlpha()...)
	rr := answerPost(h, "both-key", "/api/v1/agents/alpha/pending-question/answer", answerSingleBody)
	if rr.Code != http.StatusOK || errorCode(t, rr.Body.Bytes()) != "closed" {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
	if question.count() != 1 || len(screen.calls) != 0 {
		t.Fatalf("question answerer runs = %d, screen script calls = %d", question.count(), len(screen.calls))
	}
}

// After an answer closed the prompt, a viewer is not shown it from the cache.
func TestScreenPromptAnswerDropsTheCachedPrompt(t *testing.T) {
	screen := &fakeScreenExec{reads: []string{samplePromptLine, samplePromptLine, noPromptLine}, answer: "sent"}
	_, _, h := promptServer(t, &fakeSubagentExec{stdout: noQuestionDoc}, screen, claudeAlpha()...)
	const path = "/api/v1/agents/alpha/pending-question"
	if rr := subagentGet(h, "both-key", path); !strings.Contains(rr.Body.String(), `"kind":"prompt"`) {
		t.Fatalf("before: %s", rr.Body.String())
	}
	if rr := answerPost(h, "both-key", path+"/answer", promptAnswerBody); errorCode(t, rr.Body.Bytes()) != "closed" {
		t.Fatalf("answer: %d %s", rr.Code, rr.Body.String())
	}
	if rr := subagentGet(h, "both-key", path); !strings.Contains(rr.Body.String(), `"pending":false`) {
		t.Fatalf("after: %s", rr.Body.String())
	}
}

func TestScreenPromptArgv(t *testing.T) {
	want := []string{"nsenter", "--target", "1", "--mount", "--uts", "--ipc", "--net", "--pid", "--root", "--wd", "--",
		"runuser", "-u", "kyber", "--", "/usr/local/bin/kyber-screen-prompt", "read", "claude-code"}
	if got := screenPromptArgv(screenPromptModeRead, "claude-code"); !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %v", got)
	}
	if got := screenPromptArgv(screenPromptModeAnswer, "claude-code"); got[len(got)-2] != "answer" || len(got) != len(want) {
		t.Fatalf("argv = %v", got)
	}
}
