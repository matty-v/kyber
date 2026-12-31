package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/matty-v/kyber/pkg/permissiondenials"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// GET /api/v1/agents/{name}/permission-denials
//
// The actions the agent's harness refused in auto permission mode (MAT-265),
// newest first, read from the file the harness's own hook keeps on the agent
// disk. It is the pending-question route's pattern applied to one more
// document: the control plane execs the fixed reader in
// pkg/permissiondenials in the pod's read-only transcript-tailer container,
// with an argv it chooses entirely. The caller supplies nothing but the
// agent name.
//
// A refused action's input and reason are prompt-derived text, so the
// endpoint requires transcripts:read on the exact Agent and is no-store. The
// document goes to the caller and nowhere else: this file logs only the
// agent name and stable codes.

var (
	problemDenialsReadFailed = &subagentProblem{status: http.StatusBadGateway, code: "permission_denials_read_failed", message: "Kyber could not read this agent's blocked actions"}
	problemDenialsTimeout    = &subagentProblem{status: http.StatusGatewayTimeout, code: "permission_denials_read_timeout", message: "reading this agent's blocked actions timed out"}
)

var permissionDenialsReader = &podReader{
	script:          permissiondenials.Script,
	supports:        func(d runtimes.Descriptor) bool { return d.Supports(runtimes.AutoPermissionMode) },
	what:            "blocked actions",
	absentCode:      "permission_denials_reader_absent",
	unavailableCode: "permission_denials_reader_unavailable",
}

type permissionDenialsResponse struct {
	Supported bool `json:"supported"`
	permissiondenials.Document
	// ObservedAt is when the agent's disk was read.
	ObservedAt string `json:"observedAt"`
}

func (s *Server) handleAgentPermissionDenials(w http.ResponseWriter, r *http.Request, name string) {
	if !s.requireSensitiveResource(w, r, name, ScopeTranscriptsRead) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	target, problem := s.resolveReaderTarget(r.Context(), name, permissionDenialsReader)
	if problem != nil {
		problem.write(w)
		return
	}
	execCtx, cancel := context.WithTimeout(r.Context(), subagentExecTimeout)
	defer cancel()
	res := runPodReader(execCtx, permissionDenialsReader, target.exec, "agent-"+name, permissiondenials.Argv())
	doc, problem := interpretPermissionDenialsRead(name, res)
	if problem != nil {
		if r.Context().Err() == nil {
			problem.write(w)
		}
		return
	}
	writeJSON(w, http.StatusOK, permissionDenialsResponse{Supported: true, Document: doc, ObservedAt: res.at.UTC().Format(time.RFC3339Nano)})
}

// interpretPermissionDenialsRead turns one reader run into the document or
// the problem to report. It logs the agent name and stable codes only.
func interpretPermissionDenialsRead(agent string, out subagentExecResult) (permissiondenials.Document, *subagentProblem) {
	if out.err != nil {
		if errors.Is(out.err, context.DeadlineExceeded) {
			return permissiondenials.Document{}, problemDenialsTimeout
		}
		return permissiondenials.Document{}, problemDenialsReadFailed
	}
	var failure permissiondenials.Failure
	if json.Unmarshal(out.stdout, &failure) == nil && failure.Error != "" {
		code := "unknown"
		if failure.Error == permissiondenials.ErrInvalidArguments || failure.Error == permissiondenials.ErrInternal {
			code = failure.Error
		}
		slog.Warn("permission-denials reader refused", "agent", agent, "code", code)
		return permissiondenials.Document{}, problemDenialsReadFailed
	}
	var doc permissiondenials.Document
	if strictDecode(out.stdout, &doc) != nil || !doc.Valid() {
		// Neither the output nor the decode error is logged: both can quote
		// a refused action.
		slog.Error("permission-denials reader returned an invalid document", "agent", agent)
		return permissiondenials.Document{}, problemDenialsReadFailed
	}
	return doc, nil
}
