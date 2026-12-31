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
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/remotecommand"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/pendingquestion"
	"github.com/matty-v/kyber/pkg/runtimes"
	"github.com/matty-v/kyber/pkg/subagents"
)

// GET /api/v1/agents/{name}/subagents[?stream=1]
// GET /api/v1/agents/{name}/subagents/{id}/steps?after=<cursor>[&stream=1]
//
// The live subagent list and peek (MAT-231). Both read the agent's native
// subagent files straight from its disk by running the fixed reader in
// pkg/subagents inside the pod's transcript-tailer container, which already
// mounts that disk read-only. This follows the Codex device-status precedent
// (routes_codex_device_status.go): a server-chosen, read-only exec with a
// timeout. The caller supplies no command text; the only caller-derived values
// are a validated subagent id and a validated byte cursor.
//
// Both endpoints serve prompt-derived text (each subagent's type, task and
// steps), so both require transcripts:read, exactly like
// /logs?source=transcript. Nothing here touches the activity path.
//
// Each endpoint has two modes. The plain mode answers once (scripts, tests).
// The stream mode (stream=1) keeps one NDJSON response open for a whole
// viewing session and re-reads the pod on an interval. Every request to a
// sensitive route is one authorization decision and one audit record, so a
// console that polled would write an audit record every few seconds per
// viewer; a stream is authorized and audited once, like a followed log read
// or a terminal session (subagent_stream.go).

// subagentExecTimeout bounds one reader exec. A variable only so tests can
// shorten it.
var subagentExecTimeout = 10 * time.Second

const (
	subagentListTTL  = 3 * time.Second
	subagentCacheMax = 1024
	// The reader prints at most 256 KiB of records plus framing; anything
	// near this bound is not a document the reader wrote.
	subagentStdoutMax = 1 << 20
	subagentStderrMax = 4 << 10

	subagentReasonNotReported = "not_reported_by_runtime"
)

// SubagentExecFunc runs argv in one container of an agent pod with stdin
// attached and returns its stdout and stderr.
type SubagentExecFunc func(ctx context.Context, podName, container string, argv []string, stdin io.Reader) (stdout, stderr []byte, err error)

var errSubagentOutputTooLarge = errors.New("subagent reader output exceeded its bound")

type subagentUnsupportedResponse struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason"`
}

type subagentListResponse struct {
	Supported bool `json:"supported"`
	subagents.List
	// ObservedAt is when the agent's disk was read. Responses are shared for
	// a few seconds, so it can trail the request.
	ObservedAt string `json:"observedAt"`
}

type subagentStepsResponse struct {
	Supported bool `json:"supported"`
	subagents.Steps
}

var subagentStates = map[string]bool{"running": true, "interrupted": true, "done": true, "failed": true, "stopped": true, "ended": true}

// subagentProblem is a failed resolution or read, in API terms.
type subagentProblem struct {
	status     int
	code       string
	message    string
	retryAfter string
	// unsupported: answer 200 {"supported": false}, not an error.
	unsupported bool
}

func (p *subagentProblem) write(w http.ResponseWriter) {
	if p.unsupported {
		writeJSON(w, http.StatusOK, subagentUnsupportedResponse{Supported: false, Reason: subagentReasonNotReported})
		return
	}
	if p.retryAfter != "" {
		w.Header().Set("Retry-After", p.retryAfter)
	}
	writeJSONError(w, p.status, p.code, p.message)
}

var (
	problemReadFailed = &subagentProblem{status: http.StatusBadGateway, code: "subagent_read_failed", message: "Kyber could not read this agent's subagents"}
	problemTimeout    = &subagentProblem{status: http.StatusGatewayTimeout, code: "subagent_read_timeout", message: "reading this agent's subagents timed out; retry shortly"}
)

// podReader describes one fixed reader that runs in the transcript-tailer
// container: its program, which runtimes it understands, and the names its
// failures carry. The subagent endpoints and the pending-question endpoint
// (routes_pending_question.go) share target resolution, the exec, read
// coalescing and the stream plumbing through it.
type podReader struct {
	script string
	// supports reports whether the reader understands a runtime's files.
	supports func(runtimes.Descriptor) bool
	// what completes "... so <what> cannot be read" and the server log lines.
	what string
	// Stable API codes.
	absentCode, unavailableCode, streamLimitCode string
	streamLimitMessage                           string
	// logStderr puts the first line of a failed exec's stderr in the server
	// log. Off for a reader whose content must never reach the log by any
	// route; its failures log the byte count only.
	logStderr bool
}

var subagentReader = &podReader{
	script:             subagents.HelperScript,
	supports:           func(d runtimes.Descriptor) bool { return d.Supports(runtimes.SubagentVisibility) },
	what:               "subagents",
	absentCode:         "subagent_reader_absent",
	unavailableCode:    "subagent_reader_unavailable",
	streamLimitCode:    "subagent_stream_limit",
	streamLimitMessage: "too many open subagent streams for this agent; close one or retry shortly",
	logStderr:          true,
}

// subagentTarget is a pod a reader can run in right now.
type subagentTarget struct {
	name string
	pod  *corev1.Pod
	exec SubagentExecFunc
	// runtime is the agent's runtime id, as its descriptor spells it.
	runtime string
	// screenPrompt reports that the agent is Running on a runtime that
	// declares the screen-prompt feature: its screen may be read for a
	// prompt the harness drew itself (routes_screen_prompt.go).
	screenPrompt bool
}

// subagentReadState coalesces reads, caches the list and counts streams. Its
// zero value is ready to use, so a struct-literal Server needs no constructor.
type subagentReadState struct {
	mu      sync.Mutex
	flights map[string]*subagentFlight // agent + endpoint -> the one exec in flight
	cache   map[string]subagentCached  // agent -> last list read
	streams map[string]int             // agent + endpoint -> open streams
}

type subagentFlight struct {
	key       string
	done      chan struct{}
	out       subagentExecResult
	waiters   int
	abandoned bool
	cancel    context.CancelFunc
}

type subagentExecResult struct {
	stdout []byte
	err    error
	at     time.Time // when the read started
}

// subagentCached is one cached read. The subagent list is cached under the
// agent's name and the pending question under pendingQuestionCacheKey (and,
// merged with a screen read, under pendingQuestionScreenCacheKey); an entry
// holds whichever document its key names.
type subagentCached struct {
	podUID   types.UID
	at       time.Time
	list     subagents.List
	question pendingquestion.Document
}

func (st *subagentReadState) cached(agent string, podUID types.UID, now time.Time, maxAge time.Duration) (subagentCached, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	c, ok := st.cache[agent]
	if !ok || c.podUID != podUID || now.Sub(c.at) >= maxAge || now.Before(c.at) {
		return subagentCached{}, false
	}
	return c, true
}

// forget drops a cached read, so the next caller reads the pod.
func (st *subagentReadState) forget(agent string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.cache, agent)
}

func (st *subagentReadState) store(agent string, entry subagentCached) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cache == nil {
		st.cache = map[string]subagentCached{}
	}
	if _, exists := st.cache[agent]; !exists && len(st.cache) >= subagentCacheMax {
		oldest := ""
		for name, c := range st.cache {
			if entry.at.Sub(c.at) >= subagentListTTL {
				delete(st.cache, name)
				continue
			}
			if oldest == "" || c.at.Before(st.cache[oldest].at) {
				oldest = name
			}
		}
		if len(st.cache) >= subagentCacheMax && oldest != "" {
			delete(st.cache, oldest)
		}
	}
	st.cache[agent] = entry
}

// acquireStream counts an open stream for slot, refusing past limit.
func (st *subagentReadState) acquireStream(slot string, limit int) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.streams == nil {
		st.streams = map[string]int{}
	}
	if st.streams[slot] >= limit {
		return false
	}
	st.streams[slot]++
	return true
}

func (st *subagentReadState) releaseStream(slot string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.streams[slot] <= 1 {
		delete(st.streams, slot)
		return
	}
	st.streams[slot]--
}

func (st *subagentReadState) openStreams(slot string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.streams[slot]
}

// do runs fn as the single in-flight read for slot. A caller asking for the
// same key while it runs shares its result; a caller with a different key
// (another subagent or cursor on the steps endpoint) waits for the slot.
//
// fn runs on its own goroutine with its own deadline, detached from any one
// caller, so a caller that leaves does not fail the others sharing it and
// does not have to wait for the exec to finish. When every caller waiting on
// a read has left, the read is cancelled: no exec outlives its audience.
func (st *subagentReadState) do(ctx context.Context, slot, key string, fn func(context.Context) subagentExecResult) (subagentExecResult, error) {
	for {
		st.mu.Lock()
		if st.flights == nil {
			st.flights = map[string]*subagentFlight{}
		}
		f := st.flights[slot]
		if f != nil && (f.key != key || f.abandoned) {
			st.mu.Unlock()
			select {
			case <-f.done:
			case <-ctx.Done():
				return subagentExecResult{}, ctx.Err()
			}
			continue
		}
		if f == nil {
			execCtx, cancel := context.WithTimeout(context.Background(), subagentExecTimeout)
			f = &subagentFlight{key: key, done: make(chan struct{}), cancel: cancel}
			st.flights[slot] = f
			go func(f *subagentFlight) {
				out := fn(execCtx)
				cancel()
				st.mu.Lock()
				if st.flights[slot] == f {
					delete(st.flights, slot)
				}
				f.out = out
				st.mu.Unlock()
				close(f.done)
			}(f)
		}
		f.waiters++
		st.mu.Unlock()

		select {
		case <-f.done:
			return f.out, nil
		case <-ctx.Done():
			st.mu.Lock()
			f.waiters--
			if f.waiters == 0 {
				f.abandoned = true
				f.cancel()
			}
			st.mu.Unlock()
			return subagentExecResult{}, ctx.Err()
		}
	}
}

func (st *subagentReadState) inFlight() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.flights)
}

// parseStreamParam reads stream=1|true (on) or absent|0|false (off).
func parseStreamParam(r *http.Request) (bool, bool) {
	switch r.URL.Query().Get("stream") {
	case "", "0", "false":
		return false, true
	case "1", "true":
		return true, true
	default:
		return false, false
	}
}

// handleAgentSubagents serves both subagent endpoints. rest is the path after
// "subagents": "" for the list, "{id}/steps" for a peek read.
func (s *Server) handleAgentSubagents(w http.ResponseWriter, r *http.Request, name, rest string) {
	if !s.requireSensitiveResource(w, r, name, ScopeTranscriptsRead) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}

	steps := rest != ""
	var id string
	var after int64
	if steps {
		parts := strings.Split(rest, "/")
		if len(parts) != 2 || parts[1] != "steps" {
			writeJSONError(w, http.StatusNotFound, "not_found", "unknown action")
			return
		}
		id = parts[0]
		if !subagents.ValidID(id) {
			writeJSONError(w, http.StatusBadRequest, "invalid_subagent_id", "subagent id must be 1 to 64 lowercase hexadecimal characters")
			return
		}
		var ok bool
		if after, ok = subagents.ParseCursor(r.URL.Query().Get("after")); !ok {
			writeJSONErrorWithField(w, http.StatusBadRequest, "invalid_cursor", "after must be a non-negative integer cursor returned by this endpoint", "after")
			return
		}
	}
	stream, ok := parseStreamParam(r)
	if !ok {
		writeJSONErrorWithField(w, http.StatusBadRequest, "invalid_stream", "stream must be 1, true, 0 or false", "stream")
		return
	}

	target, problem := s.resolveSubagentTarget(r.Context(), name)
	if problem != nil {
		problem.write(w)
		return
	}

	switch {
	case stream && steps:
		s.streamSubagentSteps(w, r, target, id, after)
	case stream:
		s.streamSubagentList(w, r, target)
	case steps:
		doc, problem := s.readSubagentSteps(r.Context(), target, id, after)
		if problem != nil {
			if r.Context().Err() == nil {
				problem.write(w)
			}
			return
		}
		writeJSON(w, http.StatusOK, subagentStepsResponse{Supported: true, Steps: doc})
	default:
		doc, observed, problem := s.readSubagentList(r.Context(), target, subagentListTTL)
		if problem != nil {
			if r.Context().Err() == nil {
				problem.write(w)
			}
			return
		}
		writeJSON(w, http.StatusOK, subagentListResponse{Supported: true, List: doc, ObservedAt: observed.UTC().Format(time.RFC3339Nano)})
	}
}

// resolveSubagentTarget checks, in order, that the agent exists, that its
// runtime reports subagents, that it has a running pod with a running
// transcript tailer, and that the control plane can exec. Streams repeat it
// on every interval.
func (s *Server) resolveSubagentTarget(ctx context.Context, name string) (*subagentTarget, *subagentProblem) {
	return s.resolveReaderTarget(ctx, name, subagentReader)
}

// resolveReaderTarget is resolveSubagentTarget for any fixed reader.
func (s *Server) resolveReaderTarget(ctx context.Context, name string, reader *podReader) (*subagentTarget, *subagentProblem) {
	agent := &kyberv1.Agent{}
	if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: s.Namespace}, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			return nil, &subagentProblem{status: http.StatusNotFound, code: "not_found", message: "agent '" + name + "' not found"}
		}
		slog.Error("failed to get agent for "+reader.what, "name", name, "error", err)
		return nil, &subagentProblem{status: http.StatusInternalServerError, code: "internal_error", message: "failed to get agent"}
	}

	// A runtime whose on-disk format has not been qualified for this reader
	// answers with a normal 200 so the console can say so, rather than show
	// an error.
	descriptor, ok := runtimes.Describe(agent.Spec.Runtime)
	if !ok || !reader.supports(descriptor) {
		return nil, &subagentProblem{unsupported: true, code: "runtime_unsupported"}
	}

	pod := &corev1.Pod{}
	if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: "agent-" + name, Namespace: s.Namespace}, pod); err != nil {
		if k8serrors.IsNotFound(err) {
			return nil, &subagentProblem{status: http.StatusConflict, code: "agent_not_running", message: "agent '" + name + "' has no running pod"}
		}
		slog.Error("failed to get agent pod for "+reader.what, "name", name, "error", err)
		return nil, &subagentProblem{status: http.StatusInternalServerError, code: "internal_error", message: "failed to get agent pod"}
	}
	if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
		return nil, &subagentProblem{status: http.StatusConflict, code: "agent_not_running", message: "agent '" + name + "' has no running pod"}
	}
	switch present, running := subagentReaderContainer(pod); {
	case !present:
		return nil, &subagentProblem{status: http.StatusConflict, code: reader.absentCode,
			message: "agent '" + name + "' runs without the transcript-tailer container, so " + reader.what + " cannot be read"}
	case !running:
		return nil, &subagentProblem{status: http.StatusServiceUnavailable, code: reader.unavailableCode, retryAfter: "5",
			message: "the agent's transcript-tailer container is not running; retry shortly"}
	}

	exec := s.SubagentExec
	if exec == nil {
		if s.RestConfig == nil || s.Clientset == nil {
			return nil, &subagentProblem{status: http.StatusServiceUnavailable, code: "service_unavailable",
				message: "reads of " + reader.what + " not available: restConfig/clientset not configured"}
		}
		exec = s.execSubagentReader
	}
	return &subagentTarget{name: name, pod: pod, exec: exec, runtime: descriptor.ID,
		screenPrompt: descriptor.Supports(runtimes.ScreenPrompt) && agent.Status.Phase == kyberv1.AgentPhaseRunning}, nil
}

// readSubagentList returns the list, from the cache when it is younger than
// maxAge, and when it was read. A problem is nil on success; on a caller
// that left, the problem is irrelevant and callers check ctx.
func (s *Server) readSubagentList(ctx context.Context, t *subagentTarget, maxAge time.Duration) (subagents.List, time.Time, *subagentProblem) {
	if c, ok := s.subagentReads.cached(t.name, t.pod.UID, time.Now(), maxAge); ok {
		return c.list, c.at, nil
	}
	argv := subagents.ListArgv(agentContainerStartedMs(t.pod))
	podUID := t.pod.UID
	out, err := s.subagentReads.do(ctx, t.name+"\x00list", string(podUID), func(execCtx context.Context) subagentExecResult {
		res := runSubagentReader(execCtx, t.exec, "agent-"+t.name, argv)
		if res.err == nil {
			var doc subagents.List
			if strictDecode(res.stdout, &doc) == nil && validSubagentList(doc) {
				s.subagentReads.store(t.name, subagentCached{podUID: podUID, at: res.at, list: doc})
			}
		}
		return res
	})
	if err != nil {
		return subagents.List{}, time.Time{}, problemReadFailed
	}
	var doc subagents.List
	if problem := decodeSubagentReader(t.name, out, &doc); problem != nil {
		return subagents.List{}, time.Time{}, problem
	}
	if !validSubagentList(doc) {
		slog.Error("subagent reader returned an invalid list", "agent", t.name)
		return subagents.List{}, time.Time{}, problemReadFailed
	}
	if doc.Subagents == nil {
		doc.Subagents = []subagents.Row{}
	}
	return doc, out.at, nil
}

func (s *Server) readSubagentSteps(ctx context.Context, t *subagentTarget, id string, after int64) (subagents.Steps, *subagentProblem) {
	argv, _ := subagents.StepsArgv(id, after) // id and cursor validated by the caller
	out, err := s.subagentReads.do(ctx, t.name+"\x00steps", fmt.Sprintf("%s\x00%s\x00%d", t.pod.UID, id, after), func(execCtx context.Context) subagentExecResult {
		return runSubagentReader(execCtx, t.exec, "agent-"+t.name, argv)
	})
	if err != nil {
		return subagents.Steps{}, problemReadFailed
	}
	var doc subagents.Steps
	if problem := decodeSubagentReader(t.name, out, &doc); problem != nil {
		return subagents.Steps{}, problem
	}
	if doc.Records == nil {
		doc.Records = []json.RawMessage{}
	}
	if doc.NextCursor < after || doc.NextCursor > subagents.MaxCursor || doc.Omitted < 0 {
		slog.Error("subagent reader returned an impossible cursor", "agent", t.name)
		return subagents.Steps{}, problemReadFailed
	}
	return doc, nil
}

func validSubagentList(doc subagents.List) bool {
	if len(doc.Subagents) > subagents.MaxRows {
		return false
	}
	for _, row := range doc.Subagents {
		if !subagents.ValidID(row.ID) || !subagentStates[row.State] || row.ToolCalls < 0 || row.Depth < 0 {
			return false
		}
	}
	return true
}

func runSubagentReader(ctx context.Context, exec SubagentExecFunc, podName string, argv []string) subagentExecResult {
	return runPodReader(ctx, subagentReader, exec, podName, argv)
}

// runPodReader execs one fixed reader. Only the exec error and, for a reader
// that allows it, the first line of stderr are logged; the reader's stdout,
// which is the content the caller asked for, never is.
func runPodReader(ctx context.Context, reader *podReader, exec SubagentExecFunc, podName string, argv []string) subagentExecResult {
	at := time.Now()
	stdout, stderr, err := exec(ctx, podName, subagents.ContainerName, argv, strings.NewReader(reader.script))
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil && len(stdout) > subagentStdoutMax {
		err = errSubagentOutputTooLarge
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = context.DeadlineExceeded
		}
		// stderr stays in the server log, bounded to one line, as in the
		// device-status precedent; it is never returned to the caller.
		if reader.logStderr {
			slog.Warn("reader exec failed", "reads", reader.what, "pod", podName, "error", err, "stderr", firstLine(string(stderr)))
		} else {
			slog.Warn("reader exec failed", "reads", reader.what, "pod", podName, "error", err, "stderr_bytes", len(stderr))
		}
	}
	return subagentExecResult{stdout: stdout, err: err, at: at}
}

// decodeSubagentReader fills doc from the reader's output or returns the
// problem to report.
func decodeSubagentReader(name string, out subagentExecResult, doc any) *subagentProblem {
	if out.err != nil {
		if errors.Is(out.err, context.DeadlineExceeded) {
			return problemTimeout
		}
		return problemReadFailed
	}
	var failure subagents.Failure
	if json.Unmarshal(out.stdout, &failure) == nil && failure.Error != "" {
		problem := subagentReaderError(failure.Error)
		if problem.status == http.StatusBadGateway {
			slog.Warn("subagent reader refused", "agent", name, "code", failure.Error)
		}
		return problem
	}
	if err := strictDecode(out.stdout, doc); err != nil {
		slog.Error("subagent reader output did not decode", "agent", name, "error", err)
		return problemReadFailed
	}
	return nil
}

// subagentReaderError maps the reader's stable codes onto stable API codes.
func subagentReaderError(code string) *subagentProblem {
	switch code {
	case subagents.ErrNotFound:
		return &subagentProblem{status: http.StatusNotFound, code: "subagent_not_found", message: "this subagent is not on the agent"}
	case subagents.ErrPruned:
		return &subagentProblem{status: http.StatusGone, code: "subagent_pruned", message: "this subagent's steps are no longer on the agent; see history"}
	case subagents.ErrCursorOutOfRange:
		return &subagentProblem{status: http.StatusConflict, code: "cursor_out_of_range", message: "the cursor is past the end of this subagent's steps; restart from 0"}
	case subagents.ErrInvalidCursor:
		return &subagentProblem{status: http.StatusBadRequest, code: "invalid_cursor", message: "after must be a cursor returned by this endpoint"}
	case subagents.ErrInvalidID:
		return &subagentProblem{status: http.StatusBadRequest, code: "invalid_subagent_id", message: "subagent id must be 1 to 64 lowercase hexadecimal characters"}
	default:
		return problemReadFailed
	}
}

func strictDecode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after the reader's document")
	}
	return nil
}

// subagentReaderContainer reports whether the pod declares the tailer (a
// native sidecar today, a regular container on older pods) and whether it is
// running now.
func subagentReaderContainer(pod *corev1.Pod) (present, running bool) {
	for _, c := range pod.Spec.InitContainers {
		if c.Name == subagents.ContainerName {
			present = true
		}
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == subagents.ContainerName {
			present = true
		}
	}
	for _, list := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, st := range list {
			if st.Name == subagents.ContainerName && st.State.Running != nil {
				running = true
			}
		}
	}
	return present, running
}

// agentContainerStartedMs is the control plane's lower bound for when the
// current harness process started: the runtime container's start. The reader
// raises it with Claude Code's own process registry when that shows a later
// in-container relaunch (Restart session, crash watchdog). 0 means unknown,
// which makes every unfinished subagent read as running rather than guess.
func agentContainerStartedMs(pod *corev1.Pod) int64 {
	for _, st := range pod.Status.ContainerStatuses {
		if st.Name == defaultAgentLogsContainer && st.State.Running != nil && !st.State.Running.StartedAt.IsZero() {
			return st.State.Running.StartedAt.UnixMilli()
		}
	}
	return 0
}

// execSubagentReader is the Kubernetes implementation of SubagentExecFunc.
func (s *Server) execSubagentReader(ctx context.Context, podName, container string, argv []string, stdin io.Reader) ([]byte, []byte, error) {
	req := s.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(s.Namespace).
		SubResource("exec").
		Param("container", container).
		Param("stdin", "true").
		Param("stdout", "true").
		Param("stderr", "true")
	for _, a := range argv {
		req = req.Param("command", a)
	}
	executor, err := newExecExecutor(ctx, s.RestConfig, req.URL())
	if err != nil {
		return nil, nil, fmt.Errorf("creating executor: %w", err)
	}
	stdout := &boundedBuffer{max: subagentStdoutMax}
	stderr := &boundedBuffer{max: subagentStderrMax}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	if err == nil && stdout.overflow {
		err = errSubagentOutputTooLarge
	}
	return stdout.buf.Bytes(), stderr.buf.Bytes(), err
}

// boundedBuffer keeps at most max bytes and records that more arrived, so a
// misbehaving reader cannot grow control-plane memory.
type boundedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room < len(p) {
		b.overflow = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}
