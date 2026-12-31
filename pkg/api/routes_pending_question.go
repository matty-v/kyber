package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/matty-v/kyber/pkg/pendingquestion"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// GET /api/v1/agents/{name}/pending-question[?stream=1]
//
// The question the agent's harness is asking its operator right now, read
// from the harness's own files on the agent disk. It is the live subagent list's
// pattern applied to one more document (routes_subagents.go): the control
// plane execs the fixed reader in pkg/pendingquestion in the pod's read-only
// transcript-tailer container, with an argv it chooses entirely. The caller
// supplies nothing but the agent name.
//
// The question and its options are prompt-derived text, so the endpoint
// requires transcripts:read on the exact Agent, exactly like the subagent
// endpoints and /logs?source=transcript, and is no-store. The document goes
// to the caller and nowhere else: this file logs only the agent name and
// stable codes, and nothing here writes an Event, the Agent resource or an
// audit field from it.
//
// A prompt the harness drew on its own screen (Claude Code's "Trust this
// folder?") is in none of those files. For a caller who ALSO holds
// agents:exec on the Agent, the scope that already shows the terminal, the
// document is merged with a read of the agent's screen
// (routes_screen_prompt.go) and can then be kind "prompt". A caller with
// transcripts:read alone gets exactly the reader's document: the two are
// cached under separate keys and read in separate flights, so neither is
// ever served the other's.
//
// stream=1 keeps one NDJSON response open for a viewing session and re-reads
// on the list stream's interval, so a viewing session is one authorization
// decision and one audit record (subagent_stream.go).

const pendingQuestionTTL = subagentListTTL

var (
	problemQuestionReadFailed = &subagentProblem{status: http.StatusBadGateway, code: "pending_question_read_failed", message: "Kyber could not read this agent's pending question"}
	problemQuestionTimeout    = &subagentProblem{status: http.StatusGatewayTimeout, code: "pending_question_read_timeout", message: "reading this agent's pending question timed out; retry shortly"}
)

var pendingQuestionReader = &podReader{
	script: pendingquestion.Script,
	supports: func(d runtimes.Descriptor) bool {
		_, ok := pendingquestion.ReaderFor(d.ID)
		return ok
	},
	what:               "the pending question",
	absentCode:         "pending_question_reader_absent",
	unavailableCode:    "pending_question_reader_unavailable",
	streamLimitCode:    "pending_question_stream_limit",
	streamLimitMessage: "too many open pending-question streams for this agent; close one or retry shortly",
}

type pendingQuestionResponse struct {
	Supported bool `json:"supported"`
	pendingquestion.Document
	// ObservedAt is when the agent's disk was read. Responses are shared for
	// a few seconds, so it can trail the request.
	ObservedAt string `json:"observedAt"`
}

type pendingQuestionSnapshotLine struct {
	Type string `json:"type"`
	pendingQuestionResponse
}

func pendingQuestionSlot(agent string) string { return agent + "\x00question" }

// pendingQuestionCacheKey cannot collide with the subagent list's key, the
// bare agent name: no agent name contains a NUL.
func pendingQuestionCacheKey(agent string) string { return pendingQuestionSlot(agent) }

// pendingQuestionScreenSlot is the flight and the cache entry of the
// document merged with a screen read: apart from the plain one, so a caller
// without agents:exec never shares either.
func pendingQuestionScreenSlot(agent string) string { return pendingQuestionSlot(agent) + "\x00screen" }

func pendingQuestionScreenCacheKey(agent string) string { return pendingQuestionScreenSlot(agent) }

func newPendingQuestionResponse(doc pendingquestion.Document, observed time.Time) pendingQuestionResponse {
	return pendingQuestionResponse{Supported: true, Document: doc, ObservedAt: observed.UTC().Format(time.RFC3339Nano)}
}

func (s *Server) handleAgentPendingQuestion(w http.ResponseWriter, r *http.Request, name string) {
	if !s.requireSensitiveResource(w, r, name, ScopeTranscriptsRead) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	stream, ok := parseStreamParam(r)
	if !ok {
		writeJSONErrorWithField(w, http.StatusBadRequest, "invalid_stream", "stream must be 1, true, 0 or false", "stream")
		return
	}

	target, problem := s.resolveReaderTarget(r.Context(), name, pendingQuestionReader)
	if problem != nil {
		problem.write(w)
		return
	}
	// Decided once per request, like the route's own authorization: a stream
	// is one decision, and a credential change ends it through its context.
	screen := s.callerHoldsAgentExec(r, name)

	if stream {
		s.streamReaderSnapshots(w, r, target, pendingQuestionReader, pendingQuestionSlot(name), func(ctx context.Context, t *subagentTarget) (any, any, *subagentProblem) {
			doc, observed, problem := s.readPendingQuestion(ctx, t, screen)
			if problem != nil {
				return nil, nil, problem
			}
			return pendingQuestionSnapshotLine{Type: "snapshot", pendingQuestionResponse: newPendingQuestionResponse(doc, observed)}, doc, nil
		})
		return
	}
	doc, observed, problem := s.readPendingQuestion(r.Context(), target, screen)
	if problem != nil {
		if r.Context().Err() == nil {
			problem.write(w)
		}
		return
	}
	writeJSON(w, http.StatusOK, newPendingQuestionResponse(doc, observed))
}

// readPendingQuestion returns the document and when it was read, from the
// cache when that is younger than pendingQuestionTTL. Concurrent callers for
// one agent share one exec. With screen set (the caller holds agents:exec)
// and an agent whose screen can be read, the document is the reader's merged
// with a screen read, from its own cache entry and its own flight.
func (s *Server) readPendingQuestion(ctx context.Context, t *subagentTarget, screen bool) (pendingquestion.Document, time.Time, *subagentProblem) {
	screen = screen && t.screenPrompt
	plainKey := pendingQuestionCacheKey(t.name)
	key, slot := plainKey, pendingQuestionSlot(t.name)
	if screen {
		key, slot = pendingQuestionScreenCacheKey(t.name), pendingQuestionScreenSlot(t.name)
	}
	if c, ok := s.subagentReads.cached(key, t.pod.UID, time.Now(), pendingQuestionTTL); ok {
		return c.question, c.at, nil
	}
	reader, ok := pendingquestion.ReaderFor(t.runtime)
	if !ok { // resolveReaderTarget already refused such a runtime
		return pendingquestion.Document{}, time.Time{}, problemQuestionReadFailed
	}
	argv := pendingquestion.Argv(reader, agentContainerStartedMs(t.pod))
	podUID := t.pod.UID
	out, err := s.subagentReads.do(ctx, slot, string(podUID)+"\x00"+reader, func(execCtx context.Context) subagentExecResult {
		res := runPodReader(execCtx, pendingQuestionReader, t.exec, "agent-"+t.name, argv)
		if res.err == nil {
			if doc, ok := decodePendingQuestion(res.stdout); ok {
				// The reader's own answer, whoever asked for it.
				s.subagentReads.store(plainKey, subagentCached{podUID: podUID, at: res.at, question: doc})
				if screen {
					// Merged before it is cached or handed to the callers
					// sharing this flight, within the flight's deadline.
					if merged := s.mergeScreenPrompt(execCtx, t, doc); merged.Kind == pendingquestion.KindPrompt {
						if encoded, err := json.Marshal(merged); err == nil {
							doc, res.stdout = merged, encoded
						}
					}
					s.subagentReads.store(key, subagentCached{podUID: podUID, at: res.at, question: doc})
				}
			}
		}
		return res
	})
	if err != nil {
		return pendingquestion.Document{}, time.Time{}, problemQuestionReadFailed
	}
	return interpretPendingQuestionRead(t.name, out)
}

// readPendingQuestionFresh reads the agent's disk now: no cache and no share
// in a read that another caller started earlier. The answer route
// (routes_pending_question_answer.go) decides on it whether an answer still
// fits the question, and afterwards whether the question closed, so a
// document up to pendingQuestionTTL old is not good enough there. The result
// refreshes the reader's cache entry for the viewers of the read route. With
// screen set the document is merged with a screen read, as in
// readPendingQuestion (only a caller holding agents:exec may ask for that),
// and refreshes the merged entry too. Without it the merged entry is dropped:
// it was made from an older read, and a viewer holding agents:exec must not
// be shown a question from it that this read says was answered.
func (s *Server) readPendingQuestionFresh(ctx context.Context, t *subagentTarget, screen bool) (pendingquestion.Document, time.Time, *subagentProblem) {
	reader, ok := pendingquestion.ReaderFor(t.runtime)
	if !ok {
		return pendingquestion.Document{}, time.Time{}, problemQuestionReadFailed
	}
	execCtx, cancel := context.WithTimeout(ctx, subagentExecTimeout)
	defer cancel()
	res := runPodReader(execCtx, pendingQuestionReader, t.exec, "agent-"+t.name, pendingquestion.Argv(reader, agentContainerStartedMs(t.pod)))
	doc, at, problem := interpretPendingQuestionRead(t.name, res)
	if problem != nil {
		return doc, at, problem
	}
	s.subagentReads.store(pendingQuestionCacheKey(t.name), subagentCached{podUID: t.pod.UID, at: at, question: doc})
	if screen && t.screenPrompt {
		doc = s.mergeScreenPrompt(ctx, t, doc)
		s.subagentReads.store(pendingQuestionScreenCacheKey(t.name), subagentCached{podUID: t.pod.UID, at: at, question: doc})
	} else {
		s.subagentReads.forget(pendingQuestionScreenCacheKey(t.name))
	}
	return doc, at, nil
}

// interpretPendingQuestionRead turns one reader run into the document or the
// problem to report. It logs the agent name and stable codes only.
func interpretPendingQuestionRead(agent string, out subagentExecResult) (pendingquestion.Document, time.Time, *subagentProblem) {
	if out.err != nil {
		if errors.Is(out.err, context.DeadlineExceeded) {
			return pendingquestion.Document{}, time.Time{}, problemQuestionTimeout
		}
		return pendingquestion.Document{}, time.Time{}, problemQuestionReadFailed
	}
	var failure pendingquestion.Failure
	if json.Unmarshal(out.stdout, &failure) == nil && failure.Error != "" {
		// The code is one of the reader's own constants or is not logged.
		code := "unknown"
		if failure.Error == pendingquestion.ErrInvalidArguments || failure.Error == pendingquestion.ErrInternal {
			code = failure.Error
		}
		slog.Warn("pending-question reader refused", "agent", agent, "code", code)
		return pendingquestion.Document{}, time.Time{}, problemQuestionReadFailed
	}
	doc, ok := decodePendingQuestion(out.stdout)
	if !ok {
		// Neither the output nor the decode error is logged: both can quote
		// the question.
		slog.Error("pending-question reader returned an invalid document", "agent", agent)
		return pendingquestion.Document{}, time.Time{}, problemQuestionReadFailed
	}
	return doc, out.at, nil
}

// decodePendingQuestion accepts only a document the reader can have written.
func decodePendingQuestion(stdout []byte) (pendingquestion.Document, bool) {
	var doc pendingquestion.Document
	if strictDecode(stdout, &doc) != nil || !doc.Valid() {
		return pendingquestion.Document{}, false
	}
	return doc, true
}
