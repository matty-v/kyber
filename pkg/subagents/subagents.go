// Package subagents owns the in-pod reader behind the live subagent list and
// peek (MAT-231): GET /api/v1/agents/{name}/subagents and
// GET /api/v1/agents/{name}/subagents/{id}/steps.
//
// The reader is helper.py, embedded here and handed to the agent pod's
// transcript-tailer container by the control plane, the same way the tailer
// and pruner scripts ship as strings embedded in the control plane. The
// program text travels on the exec's stdin (`python3 -I -B - <args>`), not as
// an argv element: exec arguments are URL query parameters, and the encoded
// script (~45 KB) would sit uncomfortably close to proxy URL limits. Nothing
// is installed in the image and no image change is needed: the tailer reuses
// the agent's runtime image, which carries python3 from the shared agent base
// image, and already mounts the agent disk read-only. Python, not the bash and
// mawk the tailer uses, because the reader must parse JSON records and the
// meta files safely and stream large lines with bounded memory.
//
// The control plane chooses the whole argv. The only caller-derived values are
// a subagent id and a byte cursor, both validated here AND again by the
// helper before either is used; the helper never builds a path from anything
// else and never follows a link below the projects root.
package subagents

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// HelperScript is the in-pod reader. See the header of helper.py.
//
//go:embed helper.py
var HelperScript string

// libraryMarker is the line in helper.py that separates the reader's shared
// functions (root resolution, link-refusing opens, bounded line readers,
// session discovery) from the subagent entry point.
const libraryMarker = "\n# ---- entry point ----\n"

// LibraryScript is HelperScript without its entry point: the functions another
// fixed reader for the same container builds on, so the root resolution and
// link hardening exist once. The pending-question reader (pkg/pendingquestion)
// appends its own entry point to it. It panics if helper.py lost the marker,
// which a test pins.
func LibraryScript() string {
	head, _, found := strings.Cut(HelperScript, libraryMarker)
	if !found || strings.Contains(head, "__main__") {
		panic("subagents: helper.py has no entry-point marker")
	}
	return head + "\n"
}

// ContainerName is the container the helper runs in. It must match the
// transcript tailer's container name (pkg/controllers/agent), which a test
// there asserts; this package cannot import the controllers.
const ContainerName = "transcript-tailer"

// Interpreter is the helper's interpreter, resolved on the container's PATH.
const Interpreter = "python3"

const (
	// MaxRows bounds the live list. The helper keeps the most recently
	// launched rows and reports truncated=true when it dropped older ones.
	MaxRows = 50
	// MaxStepBytes bounds the record bytes in one steps response.
	MaxStepBytes = 256 * 1024
	// MaxCursor keeps a cursor within the integers a browser represents
	// exactly; the helper refuses longer values too.
	MaxCursor int64 = 999_999_999_999_999
)

var (
	idPattern     = regexp.MustCompile(`^[0-9a-f]{1,64}$`)
	cursorPattern = regexp.MustCompile(`^[0-9]{1,15}$`)
)

// ValidID reports whether id is a Claude Code subagent id the reader accepts.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ParseCursor parses an `after` query value. Empty means the start of the file.
func ParseCursor(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	if !cursorPattern.MatchString(raw) {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 || v > MaxCursor {
		return 0, false
	}
	return v, true
}

// Both argv builders expect HelperScript on the process's stdin; `-I` keeps
// the interpreter from importing anything from the working directory, user
// site or PYTHON* environment, and `-B` keeps it from writing bytecode.

// ListArgv is the fixed argv for the live list. harnessStartedMs is the
// control plane's lower bound for when the current harness process started
// (the agent container's start time), in Unix milliseconds; 0 means unknown.
func ListArgv(harnessStartedMs int64) []string {
	if harnessStartedMs < 0 {
		harnessStartedMs = 0
	}
	return []string{Interpreter, "-I", "-B", "-", "list", strconv.FormatInt(harnessStartedMs, 10)}
}

// StepsArgv is the fixed argv for one peek read. It returns ok=false, and no
// argv, for an id or cursor the reader would refuse.
func StepsArgv(id string, after int64) ([]string, bool) {
	if !ValidID(id) || after < 0 || after > MaxCursor {
		return nil, false
	}
	return []string{Interpreter, "-I", "-B", "-", "steps", id, strconv.FormatInt(after, 10)}, true
}

// Stable error codes the helper prints as {"error": code}.
const (
	ErrInvalidArguments = "invalid_arguments"
	ErrInvalidID        = "invalid_id"
	ErrInvalidCursor    = "invalid_cursor"
	ErrCursorOutOfRange = "cursor_out_of_range"
	ErrNotFound         = "not_found"
	ErrPruned           = "pruned"
	ErrInternal         = "internal"
)

// Row is one subagent in the live list.
type Row struct {
	ID string `json:"id"`
	// Type and Task are prompt-derived (the harness's agent type and the short
	// task label the parent gave). They are served only to callers holding
	// transcripts:read and never travel on the activity path.
	Type           *string `json:"type"`
	Task           *string `json:"task"`
	Depth          int     `json:"depth"`
	StartedAt      *string `json:"startedAt"`
	LastActivityAt *string `json:"lastActivityAt"`
	ToolCalls      int     `json:"toolCalls"`
	// State is running, interrupted, done, failed, stopped or ended.
	State string `json:"state"`
}

// List is the helper's list document.
type List struct {
	TurnStartedAt    *string `json:"turnStartedAt"`
	HarnessStartedAt *string `json:"harnessStartedAt"`
	Truncated        bool    `json:"truncated"`
	Subagents        []Row   `json:"subagents"`
}

// Steps is the helper's steps document. Records are the subagent's own
// user/assistant JSONL lines, unmodified, so clients can reuse the transcript
// parser they already have.
type Steps struct {
	Records    []json.RawMessage `json:"records"`
	NextCursor int64             `json:"nextCursor"`
	More       bool              `json:"more"`
	Omitted    int               `json:"omitted"`
	Finished   bool              `json:"finished"`
}

// Failure is the helper's error document.
type Failure struct {
	Error string `json:"error"`
}
