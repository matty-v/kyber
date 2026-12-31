// Package permissiondenials owns the in-pod reader behind
// GET /api/v1/agents/{name}/permission-denials: the actions an agent's
// harness refused while in auto permission mode (MAT-265).
//
// The Claude Code image's hook (images/claude-code/permission-denied-hook.py)
// appends one JSON line per refusal to
// ~/.claude/kyber-permission-denials.jsonl on the agent's disk. This reader
// returns the newest of them. Like the pending-question reader it is the
// live subagent reader's library (pkg/subagents) followed by its own entry
// point, sent on the stdin of `python3 -I -B -` in the agent pod's
// transcript-tailer container, which mounts the agent disk read-only. It is
// not installed in the image and writes nothing.
//
// The control plane chooses the whole argv; nothing in it comes from the
// caller.
package permissiondenials

import (
	_ "embed"
	"time"
	"unicode/utf8"

	"github.com/matty-v/kyber/pkg/subagents"
)

//go:embed denials.py
var denialsScript string

// Script is the whole program handed to the interpreter.
var Script = subagents.LibraryScript() + denialsScript

// Bounds the reader enforces and Valid re-checks.
const (
	MaxDenials     = 50
	MaxNameRunes   = 200
	MaxInputRunes  = 2000
	MaxReasonRunes = 1000
)

// KindClassifier is an action the auto mode classifier blocked.
// KindApproval is an action that needed an approval nobody could give: the
// harness would have shown a prompt, and prompts are suppressed for an
// unattended agent.
const (
	KindClassifier = "classifier"
	KindApproval   = "approval"
)

// Stable error codes the reader prints as {"error": code}.
const (
	ErrInvalidArguments = "invalid_arguments"
	ErrInternal         = "internal"
)

// Argv is the fixed argv. It expects Script on the process's stdin.
func Argv() []string {
	return []string{subagents.Interpreter, "-I", "-B", "-", "denials"}
}

// Denial is one refused action. ToolInput and Reason are prompt-derived
// text: they are served only to callers holding transcripts:read and must
// never be logged, audited or stored by the control plane.
type Denial struct {
	At        string `json:"at"`
	Kind      string `json:"kind"`
	ToolName  string `json:"toolName"`
	ToolInput string `json:"toolInput"`
	Reason    string `json:"reason"`
}

// Document is the reader's answer: the newest refusals, newest first. More
// says older ones exist beyond MaxDenials.
type Document struct {
	Denials []Denial `json:"denials"`
	More    bool     `json:"more"`
}

// Failure is the reader's error document.
type Failure struct {
	Error string `json:"error"`
}

// Valid reports whether d is a document the reader can have written. The
// control plane refuses anything else instead of passing it on.
func (d Document) Valid() bool {
	if d.Denials == nil || len(d.Denials) > MaxDenials {
		return false
	}
	for _, e := range d.Denials {
		if _, err := time.Parse(time.RFC3339Nano, e.At); err != nil {
			return false
		}
		if e.Kind != KindClassifier && e.Kind != KindApproval {
			return false
		}
		if e.ToolName == "" || utf8.RuneCountInString(e.ToolName) > MaxNameRunes ||
			utf8.RuneCountInString(e.ToolInput) > MaxInputRunes || utf8.RuneCountInString(e.Reason) > MaxReasonRunes {
			return false
		}
	}
	return true
}
