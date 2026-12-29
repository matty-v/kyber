// Package pendingquestion owns the in-pod reader behind
// GET /api/v1/agents/{name}/pending-question: the question an agent's harness
// is asking its operator right now. For Claude Code it is read from the
// harness's per-process registry (is it waiting for input?) and the question
// file its PreToolUse hook keeps beside the registry while the dialog is open
// (images/claude-code/pending-question-hook.py), never from the session
// JSONL, which Claude Code often writes only after the answer.
//
// It follows the live subagent reader (pkg/subagents, MAT-231) and is built
// on it: Script is that reader's library (root resolution, link-refusing
// opens, bounded line readers, session discovery) followed by question.py.
// The control plane sends Script on the stdin of `python3 -I -B -` in the
// agent pod's transcript-tailer container, which mounts the agent disk
// read-only. The reader is not installed in the image and writes nothing;
// the Claude Code image's hook is what writes the question file.
//
// The control plane chooses the whole argv. No value in it comes from the
// caller: the reader name is derived from the Agent's runtime and the number
// is the agent container's start time.
package pendingquestion

import (
	_ "embed"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/matty-v/kyber/pkg/subagents"
)

//go:embed question.py
var questionScript string

// Script is the whole program handed to the interpreter.
var Script = subagents.LibraryScript() + questionScript

// ContainerName and Interpreter are the subagent reader's: one container,
// one interpreter, for every fixed reader.
const (
	ContainerName = subagents.ContainerName
	Interpreter   = subagents.Interpreter
)

// Bounds the reader enforces and Valid re-checks. A call outside the counts
// is not shown in part: the reader reports nothing pending. Over-long strings
// are cut to the limit.
const (
	MaxQuestions        = 4
	MaxOptions          = 12
	MaxTextRunes        = 2000
	MaxHeaderRunes      = 100
	MaxLabelRunes       = 200
	MaxDescriptionRunes = 500
)

// KindQuestion is a question whose text and options are known. KindOther is
// a harness that is waiting for its operator's input while what it asks is
// not known (no valid question file): it carries an id and nothing else.
const (
	KindQuestion = "question"
	KindOther    = "other"
)

// Stable error codes the reader prints as {"error": code}.
const (
	ErrInvalidArguments = "invalid_arguments"
	ErrInternal         = "internal"
)

const (
	readerClaudeCode    = "claude-code"
	readerCodex         = "codex"
	maxHarnessStartedMs = 999_999_999_999_999
)

// readers maps a runtime id to the reader that understands its session
// files. A runtime is added only after its on-disk question format has been
// qualified; every other runtime is answered "not reported by runtime".
//
// Codex is served since its reader (question.py, reader readerCodex) was
// verified on a real Codex 0.179.0 agent, run in its transcript-tailer
// container: 6 of 6 async questions were reported while open and cleared,
// 4 answered by a typed message and 2 dismissed with Esc.
var readers = map[string]string{
	"claude-code": readerClaudeCode,
	"codex":       readerCodex,
}

// ReaderFor returns the reader for a runtime id, and whether there is one.
func ReaderFor(runtimeID string) (string, bool) {
	reader, ok := readers[runtimeID]
	return reader, ok
}

// Argv is the fixed argv. It expects Script on the process's stdin. reader
// must come from ReaderFor; harnessStartedMs is the agent container's start
// time in Unix milliseconds, 0 when unknown (the reader then reports nothing
// pending, because it cannot tell a live question from one a dead process
// left behind).
func Argv(reader string, harnessStartedMs int64) []string {
	if harnessStartedMs < 0 || harnessStartedMs > maxHarnessStartedMs {
		harnessStartedMs = 0
	}
	return []string{Interpreter, "-I", "-B", "-", "question", reader, strconv.FormatInt(harnessStartedMs, 10)}
}

// Option is one choice the harness offers.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Question is one question of a call. A call can ask several at once.
//
// Index is the question's position in the harness's own call, from 0, and is
// what an answer names. Claude Code answers a call's questions together, so
// its document always lists 0..n-1. Codex takes one answer at a time: its
// document lists only the questions still unanswered, each under its own
// index (the second of two is {index: 1} alone once the first is answered).
type Question struct {
	Index       int      `json:"index"`
	Text        string   `json:"text"`
	Header      string   `json:"header,omitempty"`
	Options     []Option `json:"options"`
	MultiSelect bool     `json:"multiSelect"`
}

// Document is the reader's answer. Everything but Pending is absent when
// nothing is being asked. The text fields are prompt-derived: they are
// served only to callers holding transcripts:read and must never be logged,
// audited or stored by the control plane.
type Document struct {
	Pending bool `json:"pending"`
	// ID is the harness's own id for the call: Claude Code's tool-use id
	// or Codex's call id. For KindOther it is
	// "wait-<session id>": derived from no content.
	ID string `json:"id,omitempty"`
	// Kind is KindQuestion or KindOther.
	Kind string `json:"kind,omitempty"`
	// AskedAt is always set for KindQuestion and may be absent for KindOther.
	AskedAt   string     `json:"askedAt,omitempty"`
	Questions []Question `json:"questions,omitempty"`
}

// Failure is the reader's error document.
type Failure struct {
	Error string `json:"error"`
}

var idPattern = regexp.MustCompile(`^[0-9A-Za-z_-]{1,128}$`)

// ValidID reports whether id is a native question id the reader emits.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Valid reports whether d is a document the reader can have written. The
// control plane refuses anything else instead of passing it on.
func (d Document) Valid() bool {
	if !d.Pending {
		return d.ID == "" && d.Kind == "" && d.AskedAt == "" && len(d.Questions) == 0
	}
	if !ValidID(d.ID) {
		return false
	}
	if d.Kind == KindOther {
		if d.AskedAt != "" {
			if _, err := time.Parse(time.RFC3339Nano, d.AskedAt); err != nil {
				return false
			}
		}
		return len(d.Questions) == 0
	}
	if d.Kind != KindQuestion || len(d.Questions) < 1 || len(d.Questions) > MaxQuestions {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, d.AskedAt); err != nil {
		return false
	}
	next := 0
	for _, q := range d.Questions {
		// Native positions, in order, never repeated.
		if q.Index < next || q.Index >= MaxQuestions {
			return false
		}
		next = q.Index + 1
		if !bounded(q.Text, MaxTextRunes) || (q.Header != "" && !bounded(q.Header, MaxHeaderRunes)) || q.Options == nil || len(q.Options) > MaxOptions {
			return false
		}
		for _, o := range q.Options {
			if !bounded(o.Label, MaxLabelRunes) || (o.Description != "" && !bounded(o.Description, MaxDescriptionRunes)) {
				return false
			}
		}
	}
	return true
}

func bounded(s string, limit int) bool {
	return s != "" && utf8.RuneCountInString(s) <= limit
}
