package subagents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests execute the real embedded helper with python3 against synthetic
// directory trees, the way the tailer and pruner scripts are tested. Every
// fixture is synthetic.

// base anchors record timestamps three hours before the test runs, so file
// modification times (real clock) and record times share one timeline.
var base = time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)

func ts(offset time.Duration) string { return base.Add(offset).Format("2006-01-02T15:04:05.000Z") }

func requirePython(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skipf("the subagent reader runs in a Linux sidecar; skipping on %s", runtime.GOOS)
	}
	if _, err := exec.LookPath(Interpreter); err != nil {
		t.Skipf("%s not on PATH; skipping executable helper test", Interpreter)
	}
}

// layout is one of the tailer's three projects-root layouts.
type layout string

const (
	layoutRootFS  layout = "rootfs"
	layoutOverlay layout = "overlay"
	layoutBind    layout = "bind"
)

type tree struct {
	t       *testing.T
	home    string // stands in for /agent-home
	root    string // the projects root in use
	project string
	session string
}

func newTree(t *testing.T, l layout) *tree {
	t.Helper()
	home := t.TempDir()
	root := map[layout]string{
		layoutRootFS:  filepath.Join(home, "agentroot/home/kyber/.claude/projects"),
		layoutOverlay: filepath.Join(home, "overlay/upper/home/kyber/.claude/projects"),
		layoutBind:    filepath.Join(home, "home/.claude/projects"),
	}[l]
	tr := &tree{t: t, home: home, root: root, project: filepath.Join(root, "-home-kyber-work"), session: "11111111-2222-3333-4444-555555555555"}
	mustMkdir(t, filepath.Join(tr.project, tr.session, "subagents"))
	return tr
}

func (tr *tree) env() []string {
	return append(os.Environ(),
		"TRANSCRIPT_ROOTFS_ROOT="+filepath.Join(tr.home, "agentroot/home/kyber/.claude/projects"),
		"TRANSCRIPT_OVERLAY_ROOT="+filepath.Join(tr.home, "overlay/upper/home/kyber/.claude/projects"),
		"TRANSCRIPT_BIND_ROOT="+filepath.Join(tr.home, "home/.claude/projects"),
	)
}

func (tr *tree) parentPath() string { return filepath.Join(tr.project, tr.session+".jsonl") }
func (tr *tree) subDir() string     { return filepath.Join(tr.project, tr.session, "subagents") }

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p string, data []byte, mtime time.Time) {
	t.Helper()
	mustMkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// --- synthetic records -------------------------------------------------------

func prompt(t *testing.T, at string) string {
	return jsonLine(t, map[string]any{"type": "user", "isSidechain": false, "timestamp": at, "origin": map[string]any{"kind": "human"}, "message": map[string]any{"role": "user", "content": "synthetic prompt"}})
}

func metaLine(t *testing.T, at string) string {
	return jsonLine(t, map[string]any{"type": "user", "isSidechain": false, "isMeta": true, "timestamp": at, "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "synthetic caveat"}}}})
}

func notification(t *testing.T, at, taskID, toolUseID, status string) string {
	content := fmt.Sprintf("<task-notification>\n<task-id>%s</task-id>\n<tool-use-id>%s</tool-use-id>\n<status>%s</status>\n<summary>synthetic</summary>\n</task-notification>", taskID, toolUseID, status)
	return jsonLine(t, map[string]any{"type": "user", "isSidechain": false, "timestamp": at, "origin": map[string]any{"kind": "task-notification"}, "message": map[string]any{"role": "user", "content": content}})
}

func toolResult(t *testing.T, at, toolUseID string, isError, async bool) string {
	block := map[string]any{"type": "tool_result", "tool_use_id": toolUseID, "content": []any{map[string]any{"type": "text", "text": "synthetic"}}}
	if isError {
		block["is_error"] = true
	}
	rec := map[string]any{"type": "user", "isSidechain": false, "timestamp": at, "message": map[string]any{"role": "user", "content": []any{block}}}
	if async {
		rec["toolUseResult"] = map[string]any{"status": "async_launched", "isAsync": true, "agentId": "x"}
	} else {
		rec["toolUseResult"] = map[string]any{"status": "completed"}
	}
	return jsonLine(t, rec)
}

func subPrompt(t *testing.T, id, at string) string {
	return jsonLine(t, map[string]any{"type": "user", "isSidechain": true, "agentId": id, "sessionId": "s", "timestamp": at, "message": map[string]any{"role": "user", "content": "synthetic task"}})
}

func subToolUse(t *testing.T, id, at string) string {
	return jsonLine(t, map[string]any{"type": "assistant", "isSidechain": true, "agentId": id, "sessionId": "s", "timestamp": at, "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_x", "name": "Read", "input": map[string]any{"file_path": "/synthetic"}}}}})
}

func subText(t *testing.T, id, at, text string) string {
	return jsonLine(t, map[string]any{"type": "assistant", "isSidechain": true, "agentId": id, "sessionId": "s", "timestamp": at, "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}}})
}

func subToolResult(t *testing.T, id, at string) string {
	return jsonLine(t, map[string]any{"type": "user", "isSidechain": true, "agentId": id, "sessionId": "s", "timestamp": at, "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_x", "content": "synthetic"}}}})
}

// noise is the non-conversation record mix Claude Code also writes; the
// api-request-blob deliberately carries tool_use blocks that must not count.
func noise(t *testing.T, id, at string) string {
	return jsonLine(t, map[string]any{"type": "attachment", "isSidechain": true, "agentId": id, "timestamp": at, "attachment": map[string]any{"type": "synthetic"}}) +
		jsonLine(t, map[string]any{"type": "api-request", "agentId": id, "timestamp": at}) +
		jsonLine(t, map[string]any{"type": "api-request-blob", "agentId": id, "message": map[string]any{"content": []any{map[string]any{"type": "tool_use"}, map[string]any{"type": "tool_use"}}}}) +
		jsonLine(t, map[string]any{"type": "data-flow-records", "agentId": id}) +
		jsonLine(t, map[string]any{"type": "api-request-shape", "agentId": id, "timestamp": at})
}

type sub struct {
	id        string
	agentType string
	task      string
	depth     any // nil = absent
	toolUseID string
	finished  bool
	start     time.Duration
	tools     int
	mtime     time.Time // zero = now
	noMeta    bool
	noSteps   bool
}

func (tr *tree) addSub(s sub) {
	t := tr.t
	if !s.noMeta {
		meta := map[string]any{"agentType": s.agentType, "description": s.task, "model": "synthetic-model", "toolUseId": s.toolUseID}
		if s.depth != nil {
			meta["spawnDepth"] = s.depth
		}
		if s.finished {
			meta["finished"] = true
		}
		mustWrite(t, filepath.Join(tr.subDir(), "agent-"+s.id+".meta.json"), []byte(jsonLine(t, meta)), s.mtime)
	}
	if s.noSteps {
		return
	}
	var b strings.Builder
	b.WriteString(subPrompt(t, s.id, ts(s.start)))
	b.WriteString(noise(t, s.id, ts(s.start)))
	for i := 0; i < s.tools; i++ {
		at := ts(s.start + time.Duration(i+1)*time.Second)
		b.WriteString(subToolUse(t, s.id, at))
		b.WriteString(subToolResult(t, s.id, at))
	}
	b.WriteString(subText(t, s.id, ts(s.start+time.Duration(s.tools+1)*time.Second), "synthetic answer"))
	mtime := s.mtime
	if mtime.IsZero() {
		mtime = time.Now()
	}
	mustWrite(t, filepath.Join(tr.subDir(), "agent-"+s.id+".jsonl"), []byte(b.String()), mtime)
}

func (tr *tree) writeParent(lines ...string) {
	mustWrite(tr.t, tr.parentPath(), []byte(strings.Join(lines, "")), time.Now())
}

// --- running the helper ------------------------------------------------------

func run(t *testing.T, env []string, argv []string) []byte {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(HelperScript)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper exited with %v; stderr=%s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("helper wrote to stderr: %s", stderr.String())
	}
	return stdout.Bytes()
}

func runList(t *testing.T, tr *tree, harness time.Time) List {
	t.Helper()
	ms := int64(0)
	if !harness.IsZero() {
		ms = harness.UnixMilli()
	}
	out := run(t, tr.env(), ListArgv(ms))
	var failure Failure
	if json.Unmarshal(out, &failure) == nil && failure.Error != "" {
		t.Fatalf("list failed: %s", failure.Error)
	}
	var l List
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		t.Fatalf("decoding list %q: %v", out, err)
	}
	return l
}

func runSteps(t *testing.T, tr *tree, id string, after int64) (Steps, string) {
	t.Helper()
	argv, ok := StepsArgv(id, after)
	if !ok {
		t.Fatalf("StepsArgv refused %q %d", id, after)
	}
	return decodeSteps(t, run(t, tr.env(), argv))
}

func decodeSteps(t *testing.T, out []byte) (Steps, string) {
	t.Helper()
	var failure Failure
	if json.Unmarshal(out, &failure) == nil && failure.Error != "" {
		return Steps{}, failure.Error
	}
	var s Steps
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("decoding steps %q: %v", out, err)
	}
	return s, ""
}

func rowsByID(l List) map[string]Row {
	out := map[string]Row{}
	for _, r := range l.Subagents {
		out[r.ID] = r
	}
	return out
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// --- list --------------------------------------------------------------------

func TestListStatesAndOutcomes(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutRootFS)
	now := time.Now()
	harness := now.Add(-time.Hour)
	old := now.Add(-2 * time.Hour)

	tr.addSub(sub{id: "a01", agentType: "Explore", task: "running one", toolUseID: "toolu_run", start: 10 * time.Minute, tools: 3})
	tr.addSub(sub{id: "a02", agentType: "Explore", task: "interrupted one", toolUseID: "toolu_int", start: 11 * time.Minute, tools: 1, mtime: old})
	tr.addSub(sub{id: "a03", agentType: "general-purpose", task: "bg done", toolUseID: "toolu_bgd", finished: true, start: 12 * time.Minute, tools: 2})
	tr.addSub(sub{id: "a04", agentType: "general-purpose", task: "bg failed", toolUseID: "toolu_bgf", finished: true, start: 13 * time.Minute})
	tr.addSub(sub{id: "a05", agentType: "general-purpose", task: "bg killed", toolUseID: "toolu_bgk", finished: true, start: 14 * time.Minute})
	tr.addSub(sub{id: "a06", agentType: "Plan", task: "fg done", toolUseID: "toolu_fgd", finished: true, start: 15 * time.Minute})
	tr.addSub(sub{id: "a07", agentType: "Plan", task: "fg failed", toolUseID: "toolu_fgf", finished: true, start: 16 * time.Minute})
	tr.addSub(sub{id: "a08", agentType: "Plan", task: "no evidence", toolUseID: "toolu_none", finished: true, start: 17 * time.Minute})
	tr.addSub(sub{id: "a09", agentType: "Plan", task: "launch receipt only", toolUseID: "toolu_async", finished: true, start: 18 * time.Minute})
	tr.addSub(sub{id: "a10", agentType: "Explore", task: "notified by tool use id", toolUseID: "toolu_byuse", finished: true, start: 19 * time.Minute})

	tr.writeParent(
		prompt(t, ts(0)),
		toolResult(t, ts(12*time.Minute), "toolu_bgd", false, true),
		toolResult(t, ts(15*time.Minute), "toolu_fgd", false, false),
		toolResult(t, ts(16*time.Minute), "toolu_fgf", true, false),
		toolResult(t, ts(18*time.Minute), "toolu_async", false, true),
		notification(t, ts(20*time.Minute), "a03", "toolu_bgd", "completed"),
		notification(t, ts(21*time.Minute), "a04", "toolu_bgf", "failed"),
		notification(t, ts(22*time.Minute), "a05", "toolu_bgk", "killed"),
		notification(t, ts(23*time.Minute), "zzz", "toolu_byuse", "completed"),
	)

	l := runList(t, tr, harness)
	want := map[string]string{
		"a01": "running", "a02": "interrupted", "a03": "done", "a04": "failed", "a05": "stopped",
		"a06": "done", "a07": "failed", "a08": "ended", "a09": "ended", "a10": "done",
	}
	got := rowsByID(l)
	if len(got) != len(want) {
		t.Fatalf("rows = %d, want %d: %+v", len(got), len(want), l.Subagents)
	}
	for id, state := range want {
		if got[id].State != state {
			t.Errorf("%s state = %q, want %q", id, got[id].State, state)
		}
	}
	if str(l.TurnStartedAt) != ts(0) {
		t.Errorf("turnStartedAt = %s, want %s", str(l.TurnStartedAt), ts(0))
	}
	r := got["a01"]
	if str(r.Type) != "Explore" || str(r.Task) != "running one" || r.ToolCalls != 3 || str(r.StartedAt) != ts(10*time.Minute) || str(r.LastActivityAt) != ts(10*time.Minute+4*time.Second) {
		t.Errorf("a01 row = %+v (type %s task %s start %s last %s)", r, str(r.Type), str(r.Task), str(r.StartedAt), str(r.LastActivityAt))
	}
	// Launch order.
	for i, row := range l.Subagents {
		if want := fmt.Sprintf("a%02d", i+1); row.ID != want {
			t.Errorf("row %d = %s, want %s (launch order)", i, row.ID, want)
		}
	}
	if l.Truncated {
		t.Error("truncated with ten rows")
	}
}

func TestListTurnBoundaryAndBackgroundOutlivingTurn(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutRootFS)
	now := time.Now()
	earlier := base.Add(30 * time.Minute) // before this turn began at base+40m

	// Previous turn: one finished, one background still running, one orphaned
	// by an earlier harness that has been silent since before this turn.
	tr.addSub(sub{id: "b1", agentType: "Explore", task: "previous turn, finished", finished: true, start: 1 * time.Minute, mtime: earlier})
	tr.addSub(sub{id: "b2", agentType: "Explore", task: "previous turn, still running", start: 2 * time.Minute})
	tr.addSub(sub{id: "b3", agentType: "Explore", task: "previous turn, orphaned", start: 3 * time.Minute, mtime: earlier})
	// Current turn.
	tr.addSub(sub{id: "b4", agentType: "Explore", task: "this turn", finished: true, start: 41 * time.Minute})

	tr.writeParent(
		prompt(t, ts(0)),
		toolResult(t, ts(1*time.Minute), "x", false, false),
		prompt(t, ts(40*time.Minute)),
		metaLine(t, ts(40*time.Minute+time.Second)),                // not a real prompt
		notification(t, ts(45*time.Minute), "b4", "", "completed"), // not a real prompt
		toolResult(t, ts(46*time.Minute), "y", false, false),       // not a real prompt
		`{"type":"user","isSidechain":false,"timestamp":"`+ts(50*time.Minute)+`","origin":{"kind":"human"},"message":{"content":"partial`, // still being written
	)

	l := runList(t, tr, now.Add(-10*time.Minute))
	if str(l.TurnStartedAt) != ts(40*time.Minute) {
		t.Fatalf("turnStartedAt = %s, want %s (the partial line must not count)", str(l.TurnStartedAt), ts(40*time.Minute))
	}
	got := rowsByID(l)
	if _, ok := got["b1"]; ok {
		t.Error("a subagent finished in an earlier turn must not be listed")
	}
	if _, ok := got["b3"]; ok {
		t.Error("a subagent orphaned before this turn must not be listed")
	}
	if got["b2"].State != "running" {
		t.Errorf("background subagent from an earlier turn: state %q, want running", got["b2"].State)
	}
	if got["b4"].State != "done" {
		t.Errorf("this turn's subagent: state %q, want done", got["b4"].State)
	}
	if len(got) != 2 {
		t.Errorf("rows = %v, want b2 and b4", l.Subagents)
	}
}

func TestListRestartedHarnessMarksInterrupted(t *testing.T) {
	requirePython(t)
	now := time.Now()
	for _, tc := range []struct {
		name     string
		argMs    time.Time
		registry map[string]any
		want     string
	}{
		{"container restarted after last write", now.Add(-time.Minute), nil, "interrupted"},
		{"container started before last write", now.Add(-time.Hour), nil, "running"},
		{"harness start unknown", time.Time{}, nil, "running"},
		{"in-container relaunch seen in registry", now.Add(-time.Hour), map[string]any{"kind": "interactive", "entrypoint": "cli", "tmux": "/tmp/tmux", "startedAt": now.Add(-time.Minute).UnixMilli()}, "interrupted"},
		{"registry entry that is not the harness", now.Add(-time.Hour), map[string]any{"kind": "interactive", "entrypoint": "sdk-cli", "startedAt": now.Add(-time.Minute).UnixMilli()}, "running"},
		{"malformed registry entry", now.Add(-time.Hour), map[string]any{"kind": "interactive", "entrypoint": "cli", "tmux": "x", "startedAt": "soon"}, "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, layoutOverlay)
			tr.addSub(sub{id: "c1", agentType: "Explore", task: "t", start: time.Minute, mtime: now.Add(-10 * time.Minute)})
			tr.writeParent(prompt(t, ts(0)))
			if tc.registry != nil {
				mustWrite(t, filepath.Join(filepath.Dir(tr.root), "sessions", "4242.json"), []byte(jsonLine(t, tc.registry)), time.Time{})
			}
			l := runList(t, tr, tc.argMs)
			if len(l.Subagents) != 1 || l.Subagents[0].State != tc.want {
				t.Fatalf("rows = %+v, want one %s", l.Subagents, tc.want)
			}
		})
	}
}

func TestListNestingDepth(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutBind)
	tr.addSub(sub{id: "d1", agentType: "general-purpose", task: "direct", depth: 1, start: time.Minute})
	tr.addSub(sub{id: "d2", agentType: "Explore", task: "nested", depth: 2, start: 2 * time.Minute})
	tr.addSub(sub{id: "d3", agentType: "Explore", task: "nested deeper", depth: 3, start: 3 * time.Minute})
	tr.addSub(sub{id: "d4", agentType: "Explore", task: "no depth recorded", start: 4 * time.Minute})
	tr.addSub(sub{id: "d5", agentType: "Explore", task: "nonsense depth", depth: "two", start: 5 * time.Minute})
	tr.writeParent(prompt(t, ts(0)))
	got := rowsByID(runList(t, tr, time.Time{}))
	for id, depth := range map[string]int{"d1": 0, "d2": 1, "d3": 2, "d4": 0, "d5": 0} {
		if got[id].Depth != depth {
			t.Errorf("%s depth = %d, want %d", id, got[id].Depth, depth)
		}
	}
}

func TestListCapsAtFiftyNewestInLaunchOrder(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutRootFS)
	for i := 0; i < 55; i++ {
		tr.addSub(sub{id: fmt.Sprintf("e%03x", i), agentType: "Explore", task: "fan-out", start: time.Duration(i+1) * time.Second, finished: true})
	}
	tr.writeParent(prompt(t, ts(0)))
	l := runList(t, tr, time.Time{})
	if !l.Truncated || len(l.Subagents) != MaxRows {
		t.Fatalf("truncated=%v rows=%d, want true and %d", l.Truncated, len(l.Subagents), MaxRows)
	}
	if l.Subagents[0].ID != "e005" || l.Subagents[MaxRows-1].ID != "e036" {
		t.Errorf("kept %s..%s, want the newest fifty e005..e036 in launch order", l.Subagents[0].ID, l.Subagents[MaxRows-1].ID)
	}
}

func TestListRootLayoutsAndEdgeCases(t *testing.T) {
	requirePython(t)
	for _, l := range []layout{layoutRootFS, layoutOverlay, layoutBind} {
		t.Run(string(l), func(t *testing.T) {
			tr := newTree(t, l)
			tr.addSub(sub{id: "f1", agentType: "Explore", task: "t", start: time.Minute, tools: 2})
			tr.writeParent(prompt(t, ts(0)))
			got := runList(t, tr, time.Time{})
			if len(got.Subagents) != 1 || got.Subagents[0].ToolCalls != 2 {
				t.Fatalf("rows = %+v", got.Subagents)
			}
		})
	}

	t.Run("no projects root", func(t *testing.T) {
		tr := &tree{t: t, home: t.TempDir()}
		got := runList(t, tr, time.Time{})
		if len(got.Subagents) != 0 || got.Subagents == nil {
			t.Fatalf("want an empty list, got %+v", got)
		}
	})

	t.Run("session without subagents", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		if err := os.RemoveAll(filepath.Join(tr.project, tr.session)); err != nil {
			t.Fatal(err)
		}
		tr.writeParent(prompt(t, ts(0)))
		got := runList(t, tr, time.Time{})
		if len(got.Subagents) != 0 || str(got.TurnStartedAt) != ts(0) {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("only the newest session is read", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		tr.addSub(sub{id: "f2", agentType: "Explore", task: "old session", start: time.Minute})
		tr.writeParent(prompt(t, ts(0)))
		older := time.Now().Add(-time.Hour)
		if err := os.Chtimes(tr.parentPath(), older, older); err != nil {
			t.Fatal(err)
		}
		// A newer session in another project; a subagent file alone is not
		// a session and must not win even though it is the newest file.
		other := &tree{t: t, home: tr.home, root: tr.root, project: filepath.Join(tr.root, "-other"), session: "99999999-0000-0000-0000-000000000000"}
		other.writeParent(prompt(t, ts(time.Hour)))
		if err := os.Chtimes(other.parentPath(), older.Add(time.Minute), older.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		got := runList(t, tr, time.Time{})
		if len(got.Subagents) != 0 || str(got.TurnStartedAt) != ts(time.Hour) {
			t.Fatalf("got %+v; want the newer, empty session", got)
		}
	})

	t.Run("symlinked entries are ignored", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, "agent-f3.jsonl"), []byte(subPrompt(t, "f3", ts(time.Minute))), time.Time{})
		mustWrite(t, filepath.Join(outside, "agent-f3.meta.json"), []byte(`{"agentType":"x"}`), time.Time{})
		for _, n := range []string{"agent-f3.jsonl", "agent-f3.meta.json"} {
			if err := os.Symlink(filepath.Join(outside, n), filepath.Join(tr.subDir(), n)); err != nil {
				t.Fatal(err)
			}
		}
		tr.writeParent(prompt(t, ts(0)))
		if got := runList(t, tr, time.Time{}); len(got.Subagents) != 0 {
			t.Fatalf("symlinked subagent files were read: %+v", got.Subagents)
		}
	})

	t.Run("refuses unexpected arguments", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		for _, argv := range [][]string{{"list"}, {"list", "-1"}, {"list", "1e3"}, {"list", "1", "2"}, {"remove", "1"}, {}} {
			full := append([]string{Interpreter, "-I", "-B", "-"}, argv...)
			if _, code := decodeSteps(t, run(t, tr.env(), full)); code != ErrInvalidArguments {
				t.Errorf("%v: error %q, want %q", argv, code, ErrInvalidArguments)
			}
		}
	})
}

// --- steps -------------------------------------------------------------------

func TestStepsReturnsConversationRecordsIncrementally(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutRootFS)
	tr.addSub(sub{id: "1a", agentType: "Explore", task: "t", start: time.Minute, tools: 2})
	tr.writeParent(prompt(t, ts(0)))
	path := filepath.Join(tr.subDir(), "agent-1a.jsonl")
	data, _ := os.ReadFile(path)
	var want []string
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if strings.Contains(line, `"type":"user"`) || strings.Contains(line, `"type":"assistant"`) {
			want = append(want, strings.TrimSuffix(line, "\n"))
		}
	}

	s, code := runSteps(t, tr, "1a", 0)
	if code != "" {
		t.Fatal(code)
	}
	if len(s.Records) != len(want) || s.NextCursor != int64(len(data)) || s.More || s.Finished {
		t.Fatalf("records=%d next=%d more=%v finished=%v; want %d records, next=%d", len(s.Records), s.NextCursor, s.More, s.Finished, len(want), len(data))
	}
	for i := range want {
		if string(s.Records[i]) != want[i] {
			t.Errorf("record %d is not the raw line:\n got %s\nwant %s", i, s.Records[i], want[i])
		}
	}

	// A half-written line is never consumed; once complete it is returned.
	partial := subText(t, "1a", ts(time.Hour), "late")
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(partial[:20])
	_ = f.Close()
	s2, _ := runSteps(t, tr, "1a", s.NextCursor)
	if len(s2.Records) != 0 || s2.NextCursor != s.NextCursor {
		t.Fatalf("partial line consumed: %+v", s2)
	}
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(partial[20:])
	_ = f.Close()
	// The meta now says finished.
	mustWrite(t, filepath.Join(tr.subDir(), "agent-1a.meta.json"), []byte(`{"agentType":"Explore","finished":true}`), time.Time{})
	s3, _ := runSteps(t, tr, "1a", s.NextCursor)
	if len(s3.Records) != 1 || string(s3.Records[0]) != strings.TrimSuffix(partial, "\n") || !s3.Finished || s3.NextCursor != s.NextCursor+int64(len(partial)) {
		t.Fatalf("completed line: %+v", s3)
	}
}

func TestStepsCapAndCursorResume(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutRootFS)
	tr.writeParent(prompt(t, ts(0)))
	big := strings.Repeat("x", 100*1024)
	var b strings.Builder
	var want []string
	for i := 0; i < 7; i++ {
		line := subText(t, "2b", ts(time.Duration(i)*time.Second), fmt.Sprintf("%d%s", i, big))
		want = append(want, strings.TrimSuffix(line, "\n"))
		b.WriteString(line)
		b.WriteString(noise(t, "2b", ts(0)))
	}
	huge := subText(t, "2b", ts(time.Minute), strings.Repeat("y", MaxStepBytes+10))
	b.WriteString(huge)
	tail := subText(t, "2b", ts(2*time.Minute), "after the huge one")
	b.WriteString(tail)
	want = append(want, strings.TrimSuffix(tail, "\n"))
	mustWrite(t, filepath.Join(tr.subDir(), "agent-2b.jsonl"), []byte(b.String()), time.Time{})

	var got []string
	cursor, calls, omitted := int64(0), 0, 0
	for {
		s, code := runSteps(t, tr, "2b", cursor)
		if code != "" {
			t.Fatal(code)
		}
		calls++
		size := 0
		for _, r := range s.Records {
			got = append(got, string(r))
			size += len(r)
		}
		if size > MaxStepBytes {
			t.Fatalf("call %d returned %d record bytes, over the %d cap", calls, size, MaxStepBytes)
		}
		omitted += s.Omitted
		if s.NextCursor < cursor {
			t.Fatalf("cursor went backwards: %d -> %d", cursor, s.NextCursor)
		}
		cursor = s.NextCursor
		if !s.More {
			break
		}
		if calls > 20 {
			t.Fatal("no progress")
		}
	}
	if calls < 3 {
		t.Errorf("calls = %d; the cap should have split the read", calls)
	}
	if omitted != 1 {
		t.Errorf("omitted = %d, want the one record larger than a whole response", omitted)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("resumed reads lost or duplicated records: got %d, want %d", len(got), len(want))
	}
	if cursor != int64(b.Len()) {
		t.Errorf("final cursor %d, want %d", cursor, b.Len())
	}
}

func TestStepsRefusals(t *testing.T) {
	requirePython(t)
	tr := newTree(t, layoutRootFS)
	tr.addSub(sub{id: "3c", agentType: "Explore", task: "t", start: time.Minute})
	tr.addSub(sub{id: "3d", agentType: "Explore", task: "pending", start: time.Minute, noSteps: true})
	tr.writeParent(prompt(t, ts(0)))
	size := func() int64 {
		fi, err := os.Stat(filepath.Join(tr.subDir(), "agent-3c.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}()

	// Raw argv the control plane would never build: the helper refuses them
	// itself rather than trusting its caller.
	for _, tc := range []struct {
		id, after, want string
	}{
		{"3C", "0", ErrInvalidID},
		{"../3c", "0", ErrInvalidID},
		{"", "0", ErrInvalidID},
		{"3c/", "0", ErrInvalidID},
		{strings.Repeat("a", 65), "0", ErrInvalidID},
		{"3c\n", "0", ErrInvalidID},
		{"3c", "-1", ErrInvalidCursor},
		{"3c", "1.5", ErrInvalidCursor},
		{"3c", "0x10", ErrInvalidCursor},
		{"3c", "", ErrInvalidCursor},
		{"3c", "1234567890123456", ErrInvalidCursor},
		{"3c", "7", ErrInvalidCursor}, // not a line boundary
		{"3c", strconv.FormatInt(size+1, 10), ErrCursorOutOfRange},
		{"3e", "0", ErrNotFound},
		{"3d", "5", ErrCursorOutOfRange},
	} {
		argv := []string{Interpreter, "-I", "-B", "-", "steps", tc.id, tc.after}
		if _, code := decodeSteps(t, run(t, tr.env(), argv)); code != tc.want {
			t.Errorf("steps %q %q: error %q, want %q", tc.id, tc.after, code, tc.want)
		}
	}

	// Metadata without steps in the active session: launched, nothing yet.
	if s, code := runSteps(t, tr, "3d", 0); code != "" || len(s.Records) != 0 || s.NextCursor != 0 {
		t.Errorf("pending subagent: %+v %q", s, code)
	}
}

func TestStepsPathEscapesAndPrunedFiles(t *testing.T) {
	requirePython(t)

	t.Run("symlinked step file", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		tr.writeParent(prompt(t, ts(0)))
		secret := filepath.Join(t.TempDir(), "outside.jsonl")
		mustWrite(t, secret, []byte(subPrompt(t, "4a", ts(0))), time.Time{})
		if err := os.Symlink(secret, filepath.Join(tr.subDir(), "agent-4a.jsonl")); err != nil {
			t.Fatal(err)
		}
		if _, code := runSteps(t, tr, "4a", 0); code != ErrNotFound {
			t.Errorf("error %q, want %q", code, ErrNotFound)
		}
	})

	t.Run("symlinked subagents directory", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		tr.writeParent(prompt(t, ts(0)))
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, "agent-4b.jsonl"), []byte(subPrompt(t, "4b", ts(0))), time.Time{})
		if err := os.RemoveAll(tr.subDir()); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, tr.subDir()); err != nil {
			t.Fatal(err)
		}
		if _, code := runSteps(t, tr, "4b", 0); code != ErrNotFound {
			t.Errorf("error %q, want %q", code, ErrNotFound)
		}
		if got := runList(t, tr, time.Time{}); len(got.Subagents) != 0 {
			t.Errorf("list followed a symlinked subagents directory: %+v", got.Subagents)
		}
	})

	t.Run("symlinked session directory", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		tr.writeParent(prompt(t, ts(0)))
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, "subagents", "agent-4c.jsonl"), []byte(subPrompt(t, "4c", ts(0))), time.Time{})
		if err := os.RemoveAll(filepath.Join(tr.project, tr.session)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(tr.project, tr.session)); err != nil {
			t.Fatal(err)
		}
		if _, code := runSteps(t, tr, "4c", 0); code != ErrNotFound {
			t.Errorf("error %q, want %q", code, ErrNotFound)
		}
	})

	t.Run("pruned from an older session", func(t *testing.T) {
		tr := newTree(t, layoutRootFS)
		tr.addSub(sub{id: "4d", agentType: "Explore", task: "t", start: time.Minute})
		tr.writeParent(prompt(t, ts(0)))
		older := time.Now().Add(-time.Hour)
		_ = os.Chtimes(tr.parentPath(), older, older)
		next := &tree{t: t, home: tr.home, root: tr.root, project: tr.project, session: "aaaaaaaa-0000-0000-0000-000000000000"}
		next.writeParent(prompt(t, ts(time.Hour)))

		// Still on disk: found through the older session.
		if s, code := runSteps(t, tr, "4d", 0); code != "" || len(s.Records) == 0 {
			t.Fatalf("older session lookup: %+v %q", s, code)
		}
		if err := os.Remove(filepath.Join(tr.subDir(), "agent-4d.jsonl")); err != nil {
			t.Fatal(err)
		}
		if _, code := runSteps(t, tr, "4d", 0); code != ErrPruned {
			t.Errorf("error %q, want %q", code, ErrPruned)
		}
	})
}

func TestArgvBuildersRejectUnsafeInput(t *testing.T) {
	for _, id := range []string{"", "ABC", "../x", "a b", "a\x00", strings.Repeat("f", 65), "g1"} {
		if _, ok := StepsArgv(id, 0); ok {
			t.Errorf("StepsArgv accepted id %q", id)
		}
	}
	if _, ok := StepsArgv("abc", -1); ok {
		t.Error("StepsArgv accepted a negative cursor")
	}
	if argv, ok := StepsArgv("abc", 12); !ok || argv[len(argv)-1] != "12" || argv[len(argv)-2] != "abc" {
		t.Errorf("StepsArgv = %v", argv)
	}
	for raw, want := range map[string]bool{"": true, "0": true, "123": true, "-1": false, "1.0": false, " 1": false, "1e3": false, "9999999999999999": false} {
		if _, ok := ParseCursor(raw); ok != want {
			t.Errorf("ParseCursor(%q) ok=%v, want %v", raw, ok, want)
		}
	}
	if argv := ListArgv(-5); argv[len(argv)-1] != "0" {
		t.Errorf("ListArgv(-5) = %v", argv[len(argv)-1])
	}
}

// The pending-question reader (pkg/pendingquestion) is this reader's library
// plus its own entry point, so the library must end before this reader's.
func TestLibraryScriptIsTheHelperWithoutItsEntryPoint(t *testing.T) {
	lib := LibraryScript()
	if !strings.HasPrefix(HelperScript, strings.TrimSuffix(lib, "\n")) {
		t.Fatal("the library is not a prefix of the helper")
	}
	for _, absent := range []string{"__main__", "def main("} {
		if strings.Contains(lib, absent) {
			t.Errorf("the library contains %q", absent)
		}
	}
	for _, present := range []string{"def roots(", "def open_regular(", "def lines_backwards(", "def active_session(", "def steps("} {
		if !strings.Contains(lib, present) {
			t.Errorf("the library lacks %q", present)
		}
	}
	if strings.Count(HelperScript, libraryMarker) != 1 {
		t.Fatal("helper.py must contain the entry-point marker exactly once")
	}
}
