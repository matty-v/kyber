package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/matty-v/kyber/pkg/pendingquestion"
)

// Screen prompts: a choice the agent's harness drew on its own screen
// (Claude Code's "Trust this folder?", its resume prompt). Such a prompt is
// in no file: the harness's registry does not say it is waiting and no hook
// runs, so the pending-question reader reports nothing. The in-pod script
// kyber-screen-prompt reads it off the harness's tmux pane, and answers it by
// moving the prompt's own cursor and pressing Enter.
//
// There is no route of its own. The read is merged into
// GET …/pending-question as kind "prompt" (routes_pending_question.go), and
// POST …/pending-question/answer answers it
// (routes_pending_question_answer.go).
//
// What the screen shows is terminal text, which needs agents:exec on the
// exact Agent (routes_exec.go). So the screen is read only for a caller who
// holds that scope as well as the route's transcripts:read; every other
// caller gets the reader's document as before. The text goes to that caller
// and nowhere else: this file logs the agent name, stable codes and byte
// counts only, and nothing here writes an Event, the Agent resource or an
// audit field from it. The script's argv is the mode, a constant of this
// file, and the runtime id.
//
// Only runtimes that declare the screen-prompt feature are read, and only
// while the Agent is Running. The script recognises one exact screen shape
// and answers `{"pending": false}` for everything else.

const (
	screenPromptScript = "kyber-screen-prompt"
	// The script's two modes, its first argument.
	screenPromptModeRead   = "read"
	screenPromptModeAnswer = "answer"
	// The script's largest line: a title and a detail of 2000 characters and
	// eight labels of 200, every one a character outside the BMP, which the
	// script's JSON writes as a surrogate pair of twelve bytes (67200 bytes),
	// plus framing. The decoded lengths are what is limited (Document.Valid).
	screenPromptReadStdoutMax = 72 << 10
	screenPromptStderrMax     = 4 << 10
	// Past this many remembered pods the memory is dropped: each is then
	// asked once more.
	screenPromptAbsentMax = 1024
)

// screenPromptReadTimeout bounds one screen read: a handful of tmux calls.
// A variable only so tests can shorten it.
var screenPromptReadTimeout = 5 * time.Second

// ScreenPromptExecFunc runs kyber-screen-prompt <mode> <runtimeID> in the
// agent container of podName, with stdin attached.
type ScreenPromptExecFunc func(ctx context.Context, podName, mode, runtimeID string, stdin io.Reader) (stdout, stderr []byte, err error)

// screenPromptAbsentPods is a bounded set of pods: those whose image has no
// kyber-screen-prompt, and (a second set) those whose invalid screen read
// was already logged. Its zero value is ready to use.
type screenPromptAbsentPods struct {
	mu   sync.Mutex
	pods map[types.UID]struct{}
}

func (p *screenPromptAbsentPods) has(uid types.UID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.pods[uid]
	return ok
}

// add remembers the pod and reports whether it was new.
func (p *screenPromptAbsentPods) add(uid types.UID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.pods[uid]; ok {
		return false
	}
	if p.pods == nil || len(p.pods) >= screenPromptAbsentMax {
		p.pods = map[types.UID]struct{}{}
	}
	p.pods[uid] = struct{}{}
	return true
}

// The script's `read` line.
type screenPromptReadLine struct {
	Pending bool     `json:"pending"`
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Detail  string   `json:"detail"`
	Options []string `json:"options"`
	Cursor  *int     `json:"cursor"`
}

// The script's `answer` stdin.
type screenPromptAnswerInput struct {
	ID     string `json:"id"`
	Option int    `json:"option"`
}

// callerHoldsAgentExec reports whether the request's caller may use this
// Agent's terminal. It decides only whether a response may carry terminal
// text; it writes nothing and refuses nothing.
func (s *Server) callerHoldsAgentExec(r *http.Request, name string) bool {
	caller := callerFrom(r.Context())
	return caller != nil && (caller.Scopes.full || (caller.Scopes.Has(ScopeAgentExec) && caller.AgentResources.Has(s.Namespace+"/"+name)))
}

// screenPromptExec is the exec to use, or nil when the control plane cannot
// exec at all.
func (s *Server) screenPromptExec() ScreenPromptExecFunc {
	if s.ScreenPromptExec != nil {
		return s.ScreenPromptExec
	}
	if s.RestConfig == nil || s.Clientset == nil {
		return nil
	}
	return s.execScreenPrompt
}

// mergeScreenPrompt returns the prompt on the agent's screen when the reader
// found no question it can show (nothing pending, or a wait it cannot read)
// and the screen shows one; in every other case, and on any failure, the
// reader's own document.
func (s *Server) mergeScreenPrompt(ctx context.Context, t *subagentTarget, doc pendingquestion.Document) pendingquestion.Document {
	if !t.screenPrompt || (doc.Pending && doc.Kind == pendingquestion.KindQuestion) {
		return doc
	}
	if prompt, ok := s.readScreenPrompt(ctx, t); ok && prompt.Pending {
		return prompt
	}
	return doc
}

// readScreenPrompt runs the script's `read` once. ok is false when the
// screen could not be read: no exec, an image without the script, a failed
// or timed-out exec, output that is not the script's. It never returns an
// error: a screen that cannot be read is not a reason to fail the route.
func (s *Server) readScreenPrompt(ctx context.Context, t *subagentTarget) (doc pendingquestion.Document, ok bool) {
	exec := s.screenPromptExec()
	if exec == nil || s.screenPromptAbsent.has(t.pod.UID) {
		return pendingquestion.Document{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, screenPromptReadTimeout)
	defer cancel()
	stdout, stderr, err := exec(ctx, "agent-"+t.name, screenPromptModeRead, t.runtime, strings.NewReader(""))
	// Byte counts and stable codes only: both streams can quote the screen.
	if err != nil || ctx.Err() != nil {
		exitCode := -1
		if err != nil {
			exitCode = execExitCode(err)
		}
		if err != nil && ctx.Err() == nil && (exitCode == 126 || exitCode == 127 || isMissingInPodScriptNamed(string(stderr), screenPromptScript)) {
			// An image built before the script existed. Asked once per pod.
			if s.screenPromptAbsent.add(t.pod.UID) {
				slog.Info("agent image has no screen-prompt script; its screen is not read until the pod is replaced", "agent", t.name)
			}
			return pendingquestion.Document{}, false
		}
		slog.Warn("screen prompt read failed", "agent", t.name, "exit_code", exitCode, "timed_out", ctx.Err() != nil, "stderr_bytes", len(stderr))
		return pendingquestion.Document{}, false
	}
	doc, ok = decodeScreenPrompt(stdout)
	if !ok {
		// Every poll would repeat it while the screen stays as it is: said
		// once per pod, and at debug after that.
		level := slog.LevelDebug
		if s.screenPromptInvalid.add(t.pod.UID) {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "screen prompt read returned an invalid document", "agent", t.name, "stdout_bytes", len(stdout))
	}
	return doc, ok
}

// decodeScreenPrompt accepts only a line the script can have written and
// turns it into the pending-question document.
func decodeScreenPrompt(stdout []byte) (pendingquestion.Document, bool) {
	var line screenPromptReadLine
	if len(stdout) > screenPromptReadStdoutMax || strictDecode(stdout, &line) != nil {
		return pendingquestion.Document{}, false
	}
	if !line.Pending {
		ok := line.ID == "" && line.Title == "" && line.Detail == "" && line.Options == nil && line.Cursor == nil
		return pendingquestion.Document{}, ok
	}
	if line.Cursor == nil || *line.Cursor < 0 || *line.Cursor >= len(line.Options) {
		return pendingquestion.Document{}, false
	}
	// The script writes single-spaced text, and a newline only between the
	// paragraphs of the detail. Any other control character is not its
	// output and is not passed on.
	if !screenPromptText(line.Title, false) || !screenPromptText(line.Detail, true) {
		return pendingquestion.Document{}, false
	}
	options := make([]pendingquestion.Option, 0, len(line.Options))
	for _, label := range line.Options {
		if !screenPromptText(label, false) {
			return pendingquestion.Document{}, false
		}
		options = append(options, pendingquestion.Option{Label: label})
	}
	doc := pendingquestion.Document{Pending: true, ID: line.ID, Kind: pendingquestion.KindPrompt,
		Questions: []pendingquestion.Question{{Index: 0, Text: line.Title, Detail: line.Detail, Options: options}}}
	if !doc.Valid() {
		return pendingquestion.Document{}, false
	}
	return doc, true
}

// screenPromptText reports whether s is text the script can have read off a
// screen: valid UTF-8 with no control character, other than (when paragraphs
// is set) single newlines between non-empty paragraphs.
func screenPromptText(s string, paragraphs bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	if paragraphs && (strings.HasPrefix(s, "\n") || strings.HasSuffix(s, "\n") || strings.Contains(s, "\n\n")) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(paragraphs && r == '\n') {
			return false
		}
	}
	return true
}

// answerScreenPrompt is the answer route for a prompt (doc is a fresh read
// of kind "prompt"). The caller was authorized, the body decoded and the
// Agent checked by handleAgentPendingQuestionAnswer.
func (s *Server) answerScreenPrompt(w http.ResponseWriter, r *http.Request, name string, t *subagentTarget, doc pendingquestion.Document, in pendingAnswerRequest) {
	option, code := fitScreenPromptAnswer(doc, in)
	switch code {
	case "":
	case answerUnsupported:
		writeJSONError(w, http.StatusUnprocessableEntity, answerUnsupported, "this prompt takes one of its options and no text; choose an option, or answer it in the terminal")
		return
	default:
		writeJSONError(w, http.StatusConflict, answerQuestionChanged, "the agent is no longer asking this question")
		return
	}
	exec := s.screenPromptExec()
	if exec == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "service_unavailable",
			"answering is not available: restConfig/clientset not configured")
		return
	}
	stdin, err := json.Marshal(screenPromptAnswerInput{ID: doc.ID, Option: option})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, answerFailed, "the answer could not be delivered")
		return
	}

	// From here the request no longer follows its connection, as for a
	// question: a dropped request must not leave the cursor moved and the
	// Enter unsent.
	execCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), pendingAnswerExecTimeout)
	defer cancel()
	beginManagementMutation(r)
	stdout, stderr, err := exec(execCtx, "agent-"+name, screenPromptModeAnswer, t.runtime, bytes.NewReader(stdin))
	if err != nil && execCtx.Err() == nil && (execExitCode(err) == 126 || execExitCode(err) == 127 || isMissingInPodScriptNamed(string(stderr), screenPromptScript)) {
		s.screenPromptAbsent.add(t.pod.UID)
	}
	s.reportPendingAnswer(w, r, name, t.runtime, screenPromptScript, execCtx, stdout, stderr, err, func() (string, bool) {
		return s.confirmScreenPromptAnswer(r.Context(), context.WithoutCancel(r.Context()), t, doc.ID)
	})
}

// fitScreenPromptAnswer checks the answer against the prompt on screen now.
// It returns the option's position and "", answerQuestionChanged when the
// answer is not for this prompt, or answerUnsupported when it is something a
// prompt cannot take (text, several options).
func fitScreenPromptAnswer(doc pendingquestion.Document, in pendingAnswerRequest) (int, string) {
	if doc.ID != in.ID || len(in.Answers) != 1 || *in.Answers[0].Index != 0 {
		return 0, answerQuestionChanged
	}
	a := in.Answers[0]
	if a.Option == nil {
		return 0, answerUnsupported
	}
	if *a.Option >= len(doc.Questions[0].Options) {
		return 0, answerQuestionChanged
	}
	return *a.Option, ""
}

// confirmScreenPromptAnswer re-reads the screen after the keys went out,
// until a read no longer shows the prompt or pendingAnswerConfirmTimeout
// passed: the same id still there is still open, any other screen is
// closed, and a read that could not be made is unconfirmed. gone means the
// caller left.
func (s *Server) confirmScreenPromptAnswer(request, ctx context.Context, t *subagentTarget, id string) (result string, gone bool) {
	ctx, cancel := context.WithTimeout(ctx, pendingAnswerConfirmTimeout)
	defer cancel()
	tick := time.NewTicker(pendingAnswerConfirmInterval)
	defer tick.Stop()
	result = answerResultUnconfirmed
	for {
		select {
		case <-request.Done():
			return result, true
		case <-ctx.Done():
			return result, false
		case <-tick.C:
		}
		doc, ok := s.readScreenPrompt(ctx, t)
		switch {
		case !ok:
			if ctx.Err() == nil {
				result = answerResultUnconfirmed
			}
			// Else cut off by the deadline: the read before it stands.
		case doc.Pending && doc.ID == id:
			result = answerResultStillOpen
		default:
			// The viewers of the read route must not be shown the answered
			// prompt from the cache.
			s.subagentReads.forget(pendingQuestionScreenCacheKey(t.name))
			return answerResultClosed, false
		}
	}
}

// execScreenPrompt is the Kubernetes implementation of ScreenPromptExecFunc,
// built like execSessionInput: the handshake follows ctx and both output
// streams are bounded.
func (s *Server) execScreenPrompt(ctx context.Context, podName, mode, runtimeID string, stdin io.Reader) ([]byte, []byte, error) {
	req := s.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(s.Namespace).
		SubResource("exec").
		Param("container", defaultAgentLogsContainer).
		Param("stdin", "true").
		Param("stdout", "true").
		Param("stderr", "true")
	for _, arg := range screenPromptArgv(mode, runtimeID) {
		req = req.Param("command", arg)
	}
	executor, err := newExecExecutor(ctx, s.RestConfig, req.URL())
	if err != nil {
		return nil, nil, errors.New("creating executor failed")
	}
	stdout := &boundedBuffer{max: screenPromptReadStdoutMax + 1}
	stderr := &boundedBuffer{max: screenPromptStderrMax}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	return stdout.buf.Bytes(), stderr.buf.Bytes(), err
}

// screenPromptArgv is the whole command. Its variable parts are the mode, a
// constant of this file, and the runtime id, a registered runtime that
// declares the screen-prompt feature. The prefix is execJobDispatch's: the
// harness and its tmux session live inside PID 1's namespaces and run as the
// kyber user.
func screenPromptArgv(mode, runtimeID string) []string {
	return []string{"nsenter", "--target", "1", "--mount", "--uts", "--ipc", "--net", "--pid", "--root", "--wd", "--",
		"runuser", "-u", "kyber", "--", "/usr/local/bin/" + screenPromptScript, mode, runtimeID}
}
