package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/remotecommand"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/pendingquestion"
)

// POST /api/v1/agents/{name}/pending-question/answer
//
// Answers the question the read route (routes_pending_question.go) shows, by
// having the in-pod script kyber-answer-question type the answer into the
// harness's own dialog. It types into the agent's terminal, so it needs
// agents:exec on the exact Agent, the terminal's permission; transcripts:read
// shows the question and cannot answer it.
//
// The caller names the question (its id) and, per listed question index, an
// option, a set of options or text. Everything else the script receives (the
// question text and option labels it must see on screen before any key) comes
// from a fresh read of the agent's disk, never from the caller.
//
// A prompt the harness drew on its own screen (kind "prompt", see
// routes_screen_prompt.go) is answered through the same route and body: one
// answer, index 0, an option. It is carried out by kyber-screen-prompt, which
// moves the prompt's cursor to that row and presses Enter; free text and
// several options are 422 unsupported. After `sent` the screen is read
// again: the same prompt still there is still_open, anything else closed.
//
// The answer is the operator's own words to the agent. It leaves this file
// only on the script's stdin: never in argv, a log line, an Event, the Agent
// resource, an audit field, an error message or a response. The script's
// stdout is read as one result token and its stderr is counted, not read.
//
// Results. 200 {"result": "closed" | "still_open" | "unconfirmed" |
// "partly_sent"}. The first three follow the script's `sent` and a re-read of
// the question for up to pendingAnswerConfirmTimeout: a read showed it is no
// longer open; the last read showed it still open; no read could tell.
// partly_sent is the script's own token: it stopped after some of the keys
// had gone out, so part of the answer may have been taken; nothing is
// re-read. 400 bad_request for a malformed body; 404 not_found; 409
// agent_not_running, question_changed, busy, not_on_screen,
// session_restart_in_progress, agent_session_absent; 422 unsupported; 500
// failed (or internal_error); 501 not_implemented (the runtime has no
// answerer) or runtime_image_too_old (the script is not in the agent's
// image); 502 pending_question_read_failed and 504 pending_question_timeout
// when the question could not be read before anything was typed; 503
// service_unavailable. Every 4xx and 5xx but a timed-out or broken exec
// (500 failed) means no key that changes the dialog was sent.

const (
	pendingAnswerScript = "kyber-answer-question"
	// The digits 1-9 select a row and the free-text row sits after the
	// options, so a question the script can answer has at most 8 options.
	pendingAnswerMaxOptions   = 8
	pendingAnswerMaxTextBytes = 4000
	// Past any index a harness assigns; it only bounds what is parsed.
	pendingAnswerMaxIndex = 255
	// Four answers of 4000 bytes, every byte escaped as \u00XX, plus framing.
	pendingAnswerMaxBodyBytes = 128 << 10
	pendingAnswerStdoutMax    = 256
	pendingAnswerStderrMax    = 4 << 10
)

// Variables only so tests can shorten them.
var (
	// pendingAnswerExecTimeout bounds the script. The script waits up to 2 s
	// for the pane's input lock and then gives its whole key sequence 22 s
	// (LOCK_WAIT and TOTAL in kyber-answer-question), so this is only
	// reached when the exec itself hangs.
	pendingAnswerExecTimeout = 40 * time.Second
	// How long, and how often, the question is re-read after the keys went
	// out before the answer is reported as still open.
	pendingAnswerConfirmTimeout  = 10 * time.Second
	pendingAnswerConfirmInterval = 700 * time.Millisecond
)

// pendingAnswerRuntimes are the runtimes whose dialog kyber-answer-question
// can drive. A runtime is added only after its key sequence has been proven
// on a real agent.
var pendingAnswerRuntimes = map[string]bool{"claude-code": true, "codex": true}

// The script's whole vocabulary. Anything else on its stdout is a failure.
const (
	answerSent              = "sent"
	answerPartlySent        = "partly_sent"
	answerBusy              = "busy"
	answerNotOnScreen       = "not_on_screen"
	answerQuestionChanged   = "question_changed"
	answerRestartInProgress = "session_restart_in_progress"
	answerSessionAbsent     = "agent_session_absent"
	answerUnsupported       = "unsupported"
	answerFailed            = "failed"
)

// Result values of a 200.
const (
	answerResultClosed      = "closed"
	answerResultStillOpen   = "still_open"
	answerResultUnconfirmed = "unconfirmed"
	// The script's partly_sent token, passed on as it is.
	answerResultPartlySent = answerPartlySent
)

// PendingAnswerExecFunc runs kyber-answer-question for runtimeID in the agent
// container of podName, with stdin attached.
type PendingAnswerExecFunc func(ctx context.Context, podName, runtimeID string, stdin io.Reader) (stdout, stderr []byte, err error)

type pendingAnswerRequest struct {
	ID      string                `json:"id"`
	Answers []pendingAnswerChoice `json:"answers"`
}

// pendingAnswerChoice is the caller's answer to one question: exactly one of
// option, text, or options with optional text.
type pendingAnswerChoice struct {
	Index   *int    `json:"index"`
	Option  *int    `json:"option"`
	Options *[]int  `json:"options"`
	Text    *string `json:"text"`
}

type pendingAnswerResponse struct {
	Result string `json:"result"`
}

// The script's stdin document.
type pendingAnswerScriptInput struct {
	ID        string                        `json:"id"`
	Questions []pendingAnswerScriptQuestion `json:"questions"`
}

type pendingAnswerScriptQuestion struct {
	Index       int                       `json:"index"`
	Text        string                    `json:"text"`
	Options     []string                  `json:"options"`
	MultiSelect bool                      `json:"multiSelect"`
	Answer      pendingAnswerScriptAnswer `json:"answer"`
}

type pendingAnswerScriptAnswer struct {
	Option  *int    `json:"option,omitempty"`
	Options *[]int  `json:"options,omitempty"`
	Text    *string `json:"text,omitempty"`
}

func (s *Server) handleAgentPendingQuestionAnswer(w http.ResponseWriter, r *http.Request, name string) {
	if !s.requireManagementAudit(w, r, string(ScopeAgentExec), "agent", name, ScopeAgentExec, false) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}

	in, problem := decodePendingAnswer(w, r)
	if problem != "" {
		// A fixed sentence: a decode error can quote the body.
		writeJSONError(w, http.StatusBadRequest, "bad_request", problem)
		return
	}

	agent := &kyberv1.Agent{}
	if err := s.K8sClient.Get(r.Context(), types.NamespacedName{Name: name, Namespace: s.Namespace}, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent for pending-question answer", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	if agent.Status.Phase != kyberv1.AgentPhaseRunning {
		writeJSONError(w, http.StatusConflict, "agent_not_running",
			fmt.Sprintf("agent '%s' must be Running to answer its question (current phase: %s)", name, agent.Status.Phase))
		return
	}
	if !pendingAnswerRuntimes[agent.Spec.Runtime] {
		writeJSONError(w, http.StatusNotImplemented, "not_implemented",
			fmt.Sprintf("answering a question from here is not supported on runtime '%s'; answer it in the terminal", agent.Spec.Runtime))
		return
	}
	exec := s.PendingAnswerExec
	if exec == nil {
		if s.RestConfig == nil || s.Clientset == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "service_unavailable",
				"answering is not available: restConfig/clientset not configured")
			return
		}
		exec = s.execAnswerQuestion
	}
	target, targetProblem := s.resolveReaderTarget(r.Context(), name, pendingQuestionReader)
	if targetProblem != nil {
		if targetProblem.unsupported { // an answerer without a reader: not a state this build has
			writeJSONError(w, http.StatusNotImplemented, "not_implemented", "answering a question from here is not supported on this runtime")
			return
		}
		targetProblem.write(w)
		return
	}

	// With the screen: this caller holds agents:exec.
	doc, _, readProblem := s.readPendingQuestionFresh(r.Context(), target, true)
	if readProblem != nil {
		if r.Context().Err() == nil {
			readProblem.write(w)
		}
		return
	}
	if doc.Pending && doc.Kind == pendingquestion.KindPrompt {
		// Before fitPendingAnswer: a prompt is not a question, and its
		// answer goes to another script.
		s.answerScreenPrompt(w, r, name, target, doc, in)
		return
	}
	input, code := fitPendingAnswer(doc, in)
	switch code {
	case "":
	case answerUnsupported:
		writeJSONError(w, http.StatusUnprocessableEntity, answerUnsupported, "this question cannot be answered from here; answer it in the terminal")
		return
	default:
		writeJSONError(w, http.StatusConflict, answerQuestionChanged, "the agent is no longer asking this question")
		return
	}
	stdin, err := json.Marshal(input)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, answerFailed, "the answer could not be delivered")
		return
	}

	// From here the request no longer follows its connection: a phone that
	// drops the request must not cut a key sequence in half. The script runs
	// to its own end, bounded by its own timeout.
	execCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), pendingAnswerExecTimeout)
	defer cancel()
	beginManagementMutation(r)
	stdout, stderr, err := exec(execCtx, "agent-"+name, target.runtime, bytes.NewReader(stdin))
	s.reportPendingAnswer(w, r, name, target.runtime, pendingAnswerScript, execCtx, stdout, stderr, err, func() (string, bool) {
		return s.confirmPendingAnswer(r.Context(), context.WithoutCancel(r.Context()), target, input)
	})
}

// reportPendingAnswer turns one run of an answering script (script is its
// file name) into the log line, the audit completion and the response.
// confirm is called after `sent` and returns the 200's result, or gone when
// the caller left and there is nobody to tell.
func (s *Server) reportPendingAnswer(w http.ResponseWriter, r *http.Request, name, runtimeID, script string, execCtx context.Context,
	stdout, stderr []byte, err error, confirm func() (result string, gone bool)) {
	token := strings.TrimSpace(string(stdout))
	if !knownAnswerToken(token) || len(stdout) > pendingAnswerStdoutMax {
		token = ""
	}
	exitCode := -1
	if err != nil {
		exitCode = execExitCode(err)
	}
	// Byte counts and stable codes only: both streams can quote the screen,
	// which shows the question and the answer.
	switch {
	case token == "":
		slog.Warn("pending-question answer exec did not report a result", "agent", name, "runtime", runtimeID,
			"exit_code", exitCode, "timed_out", execCtx.Err() != nil, "stdout_bytes", len(stdout), "stderr_bytes", len(stderr))
	case err != nil:
		// The script writes its token once, as the last thing it does, so
		// the token stands whatever happened to the stream afterwards. That
		// matters most for `sent`: the keys went out, and saying "failed"
		// would invite a second answer.
		slog.Warn("pending-question answer exec reported a result and an error", "agent", name, "runtime", runtimeID,
			"result", token, "exit_code", exitCode, "timed_out", execCtx.Err() != nil, "stderr_bytes", len(stderr))
	default:
		slog.Info("pending-question answer", "agent", name, "runtime", runtimeID, "result", token)
	}

	switch token {
	case answerSent:
		completeManagementMutation(r, string(ScopeAgentExec))
		result, gone := confirm()
		if gone {
			return
		}
		writeJSON(w, http.StatusOK, pendingAnswerResponse{Result: result})
	case answerPartlySent:
		// Keys reached the terminal: the mutation happened. What the dialog
		// made of them is not known, and a re-read would not say (a question
		// left open is the expected state), so the result is the token.
		completeManagementMutation(r, string(ScopeAgentExec))
		writeJSON(w, http.StatusOK, pendingAnswerResponse{Result: answerResultPartlySent})
	case answerBusy:
		writeJSONError(w, http.StatusConflict, token, "another answer or message is being typed into this agent; retry shortly")
	case answerNotOnScreen:
		writeJSONError(w, http.StatusConflict, token, "the question is not on the agent's screen; answer it in the terminal")
	case answerQuestionChanged:
		writeJSONError(w, http.StatusConflict, token, "the agent is no longer asking this question")
	case answerRestartInProgress:
		writeJSONError(w, http.StatusConflict, token, fmt.Sprintf("agent '%s' is restarting its session; retry once it settles", name))
	case answerSessionAbsent:
		writeJSONError(w, http.StatusConflict, token, fmt.Sprintf("agent '%s' has no live runtime session to answer in", name))
	case answerUnsupported:
		writeJSONError(w, http.StatusUnprocessableEntity, token, "this question cannot be answered from here; answer it in the terminal")
	default:
		// No token: the script did not run its own logic, most often because
		// the agent's image was built before it existed.
		if err != nil && execCtx.Err() == nil && (exitCode == 126 || exitCode == 127 || isMissingInPodScriptNamed(string(stderr), script)) {
			writeJSONError(w, http.StatusNotImplemented, "runtime_image_too_old",
				fmt.Sprintf("agent '%s' is running a runtime image that predates answering from here. Restart the agent onto a newer image to enable it; the terminal works in the meantime.", name))
			return
		}
		writeJSONError(w, http.StatusInternalServerError, answerFailed, "the answer could not be delivered; check the terminal")
	}
}

func knownAnswerToken(token string) bool {
	switch token {
	case answerSent, answerPartlySent, answerBusy, answerNotOnScreen, answerQuestionChanged, answerRestartInProgress, answerSessionAbsent, answerUnsupported, answerFailed:
		return true
	}
	return false
}

// decodePendingAnswer reads and checks the body on its own terms. It returns
// a fixed description of what is wrong, or "". Neither it nor its caller may
// put any part of the body in a message.
func decodePendingAnswer(w http.ResponseWriter, r *http.Request) (pendingAnswerRequest, string) {
	r.Body = http.MaxBytesReader(w, r.Body, pendingAnswerMaxBodyBytes)
	var in pendingAnswerRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF {
		return in, "invalid answer body"
	}
	if !pendingquestion.ValidID(in.ID) {
		return in, "id must be the id of the question being answered"
	}
	if len(in.Answers) < 1 || len(in.Answers) > pendingquestion.MaxQuestions {
		return in, "answers must hold one answer per question"
	}
	seen := map[int]bool{}
	for i := range in.Answers {
		a := &in.Answers[i]
		if a.Index == nil || *a.Index < 0 || *a.Index > pendingAnswerMaxIndex {
			return in, "every answer needs the index of its question"
		}
		if seen[*a.Index] {
			return in, "a question can be answered only once"
		}
		seen[*a.Index] = true
		if a.Text != nil {
			text, ok := cleanAnswerText(*a.Text)
			if !ok {
				return in, "answer text must be 1 to 4000 bytes and not blank"
			}
			a.Text = &text
		}
		switch {
		case a.Option != nil:
			if a.Options != nil || a.Text != nil || *a.Option < 0 {
				return in, "an answer is one option, text, or options with optional text"
			}
		case a.Options != nil:
			picked := map[int]bool{}
			for _, o := range *a.Options {
				if o < 0 || picked[o] {
					return in, "options must be distinct option positions"
				}
				picked[o] = true
			}
			if len(*a.Options) > pendingquestion.MaxOptions || (len(*a.Options) == 0 && a.Text == nil) {
				return in, "an answer is one option, text, or options with optional text"
			}
		case a.Text == nil:
			return in, "an answer is one option, text, or options with optional text"
		}
	}
	return in, ""
}

// cleanAnswerText drops every control character but the newline (a carriage
// return, a tab and an escape among them: the text is pasted into a
// terminal) and reports whether what is left is an answer.
func cleanAnswerText(text string) (string, bool) {
	cleaned := strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
	if len(cleaned) > pendingAnswerMaxTextBytes || strings.TrimSpace(cleaned) == "" {
		return "", false
	}
	return cleaned, true
}

// fitPendingAnswer checks the answers against the question the agent is
// asking now and builds the script's input from that question. It returns ""
// and the input, answerQuestionChanged when the answers are not for what is
// being asked, or answerUnsupported when the script cannot drive it.
func fitPendingAnswer(doc pendingquestion.Document, in pendingAnswerRequest) (pendingAnswerScriptInput, string) {
	if !doc.Pending || doc.Kind != pendingquestion.KindQuestion || doc.ID != in.ID || len(doc.Questions) != len(in.Answers) {
		return pendingAnswerScriptInput{}, answerQuestionChanged
	}
	answers := map[int]pendingAnswerChoice{}
	for _, a := range in.Answers {
		answers[*a.Index] = a
	}
	out := pendingAnswerScriptInput{ID: doc.ID, Questions: make([]pendingAnswerScriptQuestion, 0, len(doc.Questions))}
	unsupported := false
	for _, q := range doc.Questions {
		a, ok := answers[q.Index]
		if !ok {
			return pendingAnswerScriptInput{}, answerQuestionChanged
		}
		delete(answers, q.Index) // two listed questions with one index cannot share an answer
		switch {
		case a.Option != nil:
			if q.MultiSelect || *a.Option >= len(q.Options) {
				return pendingAnswerScriptInput{}, answerQuestionChanged
			}
		case a.Options != nil:
			if !q.MultiSelect {
				return pendingAnswerScriptInput{}, answerQuestionChanged
			}
			for _, o := range *a.Options {
				if o >= len(q.Options) {
					return pendingAnswerScriptInput{}, answerQuestionChanged
				}
			}
		}
		if len(q.Options) > pendingAnswerMaxOptions {
			unsupported = true
		}
		labels := make([]string, 0, len(q.Options))
		for _, o := range q.Options {
			labels = append(labels, o.Label)
		}
		out.Questions = append(out.Questions, pendingAnswerScriptQuestion{
			Index: q.Index, Text: q.Text, Options: labels, MultiSelect: q.MultiSelect,
			Answer: pendingAnswerScriptAnswer{Option: a.Option, Options: a.Options, Text: a.Text},
		})
	}
	if unsupported {
		return pendingAnswerScriptInput{}, answerUnsupported
	}
	return out, ""
}

// confirmPendingAnswer re-reads the question after the keys went out, until
// a read shows it closed or pendingAnswerConfirmTimeout passed. closed is
// returned only for a read that shows it; otherwise the result is what the
// last read showed: still open, or unconfirmed when that read could not tell
// (it failed, its document was not valid, or the harness is in a wait whose
// question cannot be read). gone means the caller left and there is nobody
// to tell.
func (s *Server) confirmPendingAnswer(request, ctx context.Context, t *subagentTarget, sent pendingAnswerScriptInput) (result string, gone bool) {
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
		doc, _, problem := s.readPendingQuestionFresh(ctx, t, false)
		if problem != nil {
			if ctx.Err() == nil {
				result = answerResultUnconfirmed
			}
			// Else cut off by the deadline: the read before it stands.
			continue
		}
		result = pendingAnswerState(doc, sent)
		if result == answerResultClosed {
			return result, false
		}
	}
}

// pendingAnswerState is what one valid read says about the questions that
// were answered.
//
//   - closed: nothing is pending, or a readable question is pending that no
//     longer lists any answered index (another question, or the rest of this
//     one: Claude Code closes the whole call at once, Codex takes answers
//     one at a time and lists only what is unanswered).
//   - still open: an answered index is still listed under the same id.
//   - unconfirmed: the harness is waiting on something that cannot be read
//     (kind other). The answered question may be behind it or gone.
func pendingAnswerState(doc pendingquestion.Document, sent pendingAnswerScriptInput) string {
	if !doc.Pending {
		return answerResultClosed
	}
	if doc.Kind != pendingquestion.KindQuestion {
		return answerResultUnconfirmed
	}
	if doc.ID != sent.ID {
		return answerResultClosed
	}
	for _, q := range doc.Questions {
		for _, a := range sent.Questions {
			if q.Index == a.Index {
				return answerResultStillOpen
			}
		}
	}
	return answerResultClosed
}

// execAnswerQuestion is the Kubernetes implementation of
// PendingAnswerExecFunc. The argv prefix is execJobDispatch's
// (routes_agent_jobs.go): the harness and its tmux session live inside PID
// 1's namespaces and run as the kyber user. Unlike it, the handshake follows
// ctx and both output streams are bounded.
func (s *Server) execAnswerQuestion(ctx context.Context, podName, runtimeID string, stdin io.Reader) ([]byte, []byte, error) {
	req := s.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(s.Namespace).
		SubResource("exec").
		Param("container", defaultAgentLogsContainer).
		Param("stdin", "true").
		Param("stdout", "true").
		Param("stderr", "true")
	for _, arg := range pendingAnswerArgv(runtimeID) {
		req = req.Param("command", arg)
	}
	executor, err := newExecExecutor(ctx, s.RestConfig, req.URL())
	if err != nil {
		return nil, nil, errors.New("creating executor failed")
	}
	stdout := &boundedBuffer{max: pendingAnswerStdoutMax + 1}
	stderr := &boundedBuffer{max: pendingAnswerStderrMax}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	return stdout.buf.Bytes(), stderr.buf.Bytes(), err
}

// pendingAnswerArgv is the whole command. Its one variable part is the
// runtime id, which the caller has checked against pendingAnswerRuntimes.
func pendingAnswerArgv(runtimeID string) []string {
	return []string{"nsenter", "--target", "1", "--mount", "--uts", "--ipc", "--net", "--pid", "--root", "--wd", "--",
		"runuser", "-u", "kyber", "--", "/usr/local/bin/" + pendingAnswerScript, runtimeID}
}
