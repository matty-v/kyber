package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// Streamed subagent reads (stream=1). One viewing session is one request,
// so it is one authorization decision and one audit record, like a followed
// log read or a terminal session. The response is NDJSON: one JSON object
// per line, flushed per line. Every line has a "type":
//
//	snapshot  list stream: the plain list body; sent on open, then on change
//	steps     steps stream: {"records", "nextCursor", "omitted"}
//	heartbeat {"observedAt"}; at least every subagentStreamTiming.heartbeat
//	error     {"error": {"code", "message"}}; transient, the stream stays open
//	end       {"reason"} (+ "nextCursor" on steps); the last line
//
// Credential revocation reaches a stream through the request context, which
// the live-operator guard cancels when the caller's access changes.

// subagentStreamTiming is a variable only so tests can shorten it.
var subagentStreamTiming = struct {
	listPoll, stepsPoll, heartbeat, maxAge, writeLimit time.Duration
}{
	listPoll:   5 * time.Second,
	stepsPoll:  2 * time.Second,
	heartbeat:  15 * time.Second,
	maxAge:     15 * time.Minute,
	writeLimit: 10 * time.Second,
}

// subagentStreamLimit caps open streams of each kind per agent. Each stream
// polls the pod, so the cap bounds exec load as well as connections.
const subagentStreamLimit = 8

// Stream end reasons. Those that come from a check or a reader refusal reuse
// that check's API error code.
const (
	subagentEndFinished    = "finished"
	subagentEndMaxDuration = "max_duration"
	subagentEndPodReplaced = "pod_replaced"
	subagentEndUnsupported = "runtime_unsupported"
)

type subagentStreamLine struct {
	Type       string       `json:"type"`
	ObservedAt string       `json:"observedAt,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	NextCursor *int64       `json:"nextCursor,omitempty"`
	Error      *ErrorDetail `json:"error,omitempty"`
}

type subagentSnapshotLine struct {
	Type string `json:"type"`
	subagentListResponse
}

type subagentStepsLine struct {
	Type       string            `json:"type"`
	Records    []json.RawMessage `json:"records"`
	NextCursor int64             `json:"nextCursor"`
	Omitted    int               `json:"omitted"`
}

// subagentStreamEnd maps a resolution or read problem to the reason that
// ends a stream, or "" when the problem is transient and the stream goes on.
func subagentStreamEnd(p *subagentProblem) string {
	if p.unsupported {
		return subagentEndUnsupported
	}
	switch p.code {
	case "not_found":
		return "agent_not_found"
	case "agent_not_running", "subagent_reader_absent", "pending_question_reader_absent",
		"subagent_not_found", "subagent_pruned", "cursor_out_of_range", "invalid_cursor", "invalid_subagent_id":
		return p.code
	}
	return ""
}

// subagentStream writes NDJSON lines with a bounded write each.
type subagentStream struct {
	w       http.ResponseWriter
	flusher http.Flusher
	rc      *http.ResponseController
}

// openSubagentStream counts a stream for slot and writes the stream headers,
// or writes the refusal and returns nil. The release func must be deferred.
func (s *Server) openSubagentStream(w http.ResponseWriter, slot string) (*subagentStream, func()) {
	return s.openReaderStream(w, subagentReader, slot)
}

// openReaderStream is openSubagentStream for any fixed reader.
func (s *Server) openReaderStream(w http.ResponseWriter, reader *podReader, slot string) (*subagentStream, func()) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming_unavailable", "streaming is unavailable")
		return nil, nil
	}
	if !s.subagentReads.acquireStream(slot, subagentStreamLimit) {
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusTooManyRequests, reader.streamLimitCode, reader.streamLimitMessage)
		return nil, nil
	}
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "private, no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	// Send the headers now: the first line waits for a pod read.
	flusher.Flush()
	return &subagentStream{w: w, flusher: flusher, rc: http.NewResponseController(w)},
		func() { s.subagentReads.releaseStream(slot) }
}

// send writes one line. The server's WriteTimeout would cut a long stream,
// so each write gets its own deadline instead, as on the task-event stream.
func (st *subagentStream) send(line any) error {
	b, err := json.Marshal(line)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_ = st.rc.SetWriteDeadline(time.Now().Add(subagentStreamTiming.writeLimit))
	defer func() { _ = st.rc.SetWriteDeadline(time.Time{}) }()
	if _, err := st.w.Write(b); err != nil {
		return err
	}
	st.flusher.Flush()
	return nil
}

func (st *subagentStream) heartbeat() error {
	return st.send(subagentStreamLine{Type: "heartbeat", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)})
}

func (st *subagentStream) problem(p *subagentProblem) error {
	return st.send(subagentStreamLine{Type: "error", Error: &ErrorDetail{Code: p.code, Message: p.message}})
}

func (st *subagentStream) end(reason string, cursor *int64) {
	_ = st.send(subagentStreamLine{Type: "end", Reason: reason, NextCursor: cursor})
}

// recheck re-resolves the agent between reads. It returns the target to read
// from, or the end reason, or neither when the problem is transient.
func (s *Server) recheckSubagentTarget(ctx context.Context, name string, podUID types.UID) (*subagentTarget, string, *subagentProblem) {
	return s.recheckReaderTarget(ctx, name, subagentReader, podUID)
}

func (s *Server) recheckReaderTarget(ctx context.Context, name string, reader *podReader, podUID types.UID) (*subagentTarget, string, *subagentProblem) {
	t, problem := s.resolveReaderTarget(ctx, name, reader)
	if problem != nil {
		if reason := subagentStreamEnd(problem); reason != "" {
			return nil, reason, nil
		}
		return nil, "", problem
	}
	if t.pod.UID != podUID {
		return nil, subagentEndPodReplaced, nil
	}
	return t, "", nil
}

// streamSubagentList serves GET .../subagents?stream=1.
func (s *Server) streamSubagentList(w http.ResponseWriter, r *http.Request, target *subagentTarget) {
	s.streamReaderSnapshots(w, r, target, subagentReader, target.name+"\x00list", func(ctx context.Context, t *subagentTarget) (any, any, *subagentProblem) {
		doc, observed, problem := s.readSubagentList(ctx, t, subagentListTTL)
		if problem != nil {
			return nil, nil, problem
		}
		return subagentSnapshotLine{Type: "snapshot", subagentListResponse: subagentListResponse{
			Supported: true, List: doc, ObservedAt: observed.UTC().Format(time.RFC3339Nano),
		}}, doc, nil
	})
}

// streamReaderSnapshots is the snapshot stream shared by the subagent list
// and the pending question: it sends read's line on open and then only when
// content (the document without its read time) changes, heartbeats in
// between, and ends when the agent can no longer be read. After an error
// line the next good read is always sent, changed or not: a client drops
// what it was showing when told a read failed, and must be told again.
func (s *Server) streamReaderSnapshots(w http.ResponseWriter, r *http.Request, target *subagentTarget, reader *podReader, slot string,
	read func(context.Context, *subagentTarget) (line, content any, problem *subagentProblem)) {
	stream, release := s.openReaderStream(w, reader, slot)
	if stream == nil {
		return
	}
	defer release()
	ctx := r.Context()
	timing := subagentStreamTiming
	poll := time.NewTicker(timing.listPoll)
	heartbeat := time.NewTicker(timing.heartbeat)
	maxAge := time.NewTimer(timing.maxAge)
	defer poll.Stop()
	defer heartbeat.Stop()
	defer maxAge.Stop()

	podUID := target.pod.UID
	var last []byte
	t := target
	for {
		if t != nil {
			line, content, problem := read(ctx, t)
			if ctx.Err() != nil {
				return
			}
			if problem != nil {
				last = nil
				if stream.problem(problem) != nil {
					return
				}
			} else if key, err := json.Marshal(content); err == nil && !bytes.Equal(key, last) {
				// observedAt changes on every read; only the content decides.
				last = key
				if stream.send(line) != nil {
					return
				}
			}
		}
		t = nil
		select {
		case <-ctx.Done():
			return
		case <-maxAge.C:
			stream.end(subagentEndMaxDuration, nil)
			return
		case <-heartbeat.C:
			if stream.heartbeat() != nil {
				return
			}
		case <-poll.C:
			next, reason, problem := s.recheckReaderTarget(ctx, target.name, reader, podUID)
			switch {
			case ctx.Err() != nil:
				return
			case reason != "":
				stream.end(reason, nil)
				return
			case problem != nil:
				last = nil
				if stream.problem(problem) != nil {
					return
				}
			default:
				t = next
			}
		}
	}
}

// streamSubagentSteps serves GET .../subagents/{id}/steps?after=N&stream=1.
// It catches up from the cursor in reader-sized batches, then tails.
func (s *Server) streamSubagentSteps(w http.ResponseWriter, r *http.Request, target *subagentTarget, id string, after int64) {
	stream, release := s.openSubagentStream(w, target.name+"\x00steps")
	if stream == nil {
		return
	}
	defer release()
	ctx := r.Context()
	timing := subagentStreamTiming
	poll := time.NewTicker(timing.stepsPoll)
	heartbeat := time.NewTicker(timing.heartbeat)
	maxAge := time.NewTimer(timing.maxAge)
	defer poll.Stop()
	defer heartbeat.Stop()
	defer maxAge.Stop()

	podUID := target.pod.UID
	cursor := after
	t := target
	for {
		// Read until the reader has nothing more right now.
		for t != nil {
			select {
			case <-maxAge.C:
				stream.end(subagentEndMaxDuration, &cursor)
				return
			default:
			}
			doc, problem := s.readSubagentSteps(ctx, t, id, cursor)
			if ctx.Err() != nil {
				return
			}
			if problem != nil {
				if reason := subagentStreamEnd(problem); reason != "" {
					stream.end(reason, &cursor)
					return
				}
				if stream.problem(problem) != nil {
					return
				}
				break
			}
			cursor = doc.NextCursor
			if len(doc.Records) > 0 || doc.Omitted > 0 {
				if stream.send(subagentStepsLine{Type: "steps", Records: doc.Records, NextCursor: cursor, Omitted: doc.Omitted}) != nil {
					return
				}
			}
			if doc.More {
				continue
			}
			if doc.Finished {
				stream.end(subagentEndFinished, &cursor)
				return
			}
			break
		}
		t = nil
		select {
		case <-ctx.Done():
			return
		case <-maxAge.C:
			stream.end(subagentEndMaxDuration, &cursor)
			return
		case <-heartbeat.C:
			if stream.heartbeat() != nil {
				return
			}
		case <-poll.C:
			next, reason, problem := s.recheckSubagentTarget(ctx, target.name, podUID)
			switch {
			case ctx.Err() != nil:
				return
			case reason != "":
				stream.end(reason, &cursor)
				return
			case problem != nil:
				if stream.problem(problem) != nil {
					return
				}
			default:
				t = next
			}
		}
	}
}
