package pendingquestion

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// These tests execute the real embedded program with python3 against
// synthetic directory trees, like pkg/subagents/helper_test.go. Every fixture
// is synthetic: the shapes mirror Claude Code 2.1.358's session registry, the
// question file Kyber's hook writes and a Codex 0.179.0 rollout; the content
// is invented.

// base anchors record timestamps three hours before the test runs. The
// harness is taken to have started then, so every record below is "after
// the current harness process started" unless a test says otherwise.
var base = time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)

func ts(offset time.Duration) string { return base.Add(offset).Format("2006-01-02T15:04:05.000Z") }

func requirePython(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skipf("the reader runs in a Linux sidecar; skipping on %s", runtime.GOOS)
	}
	if _, err := exec.LookPath(Interpreter); err != nil {
		t.Skipf("%s not on PATH; skipping executable reader test", Interpreter)
	}
}

// tree stands in for the tailer's view of an agent disk. sub is the path
// below the agent's home that the tailer's three roots point at:
// ".claude/projects" or ".codex/sessions".
type tree struct {
	t    *testing.T
	home string // stands in for /agent-home
	sub  string
	root string // the root in use (the durable-rootfs layout)
}

func newTree(t *testing.T, sub string) *tree {
	t.Helper()
	home := t.TempDir()
	tr := &tree{t: t, home: home, sub: sub, root: filepath.Join(home, "agentroot/home/kyber", sub)}
	mustMkdir(t, tr.root)
	return tr
}

func (tr *tree) env() []string {
	return append(os.Environ(),
		"TRANSCRIPT_ROOTFS_ROOT="+filepath.Join(tr.home, "agentroot/home/kyber", tr.sub),
		"TRANSCRIPT_OVERLAY_ROOT="+filepath.Join(tr.home, "overlay/upper/home/kyber", tr.sub),
		"TRANSCRIPT_BIND_ROOT="+filepath.Join(tr.home, "home", tr.sub),
	)
}

const claudeSession = "11111111-2222-3333-4444-555555555555"

func (tr *tree) sessionPath() string {
	return filepath.Join(tr.root, "-home-kyber-work", claudeSession+".jsonl")
}

func (tr *tree) rolloutPath() string {
	return filepath.Join(tr.root, "2026", "12", "28", "rollout-2026-12-28T15-44-02-01a2bed3-0000-7000-8000-000000000001.jsonl")
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p string, data string, mtime time.Time) {
	t.Helper()
	mustMkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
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

type obj = map[string]any

// --- running the reader ------------------------------------------------------

func runRaw(t *testing.T, env []string, argv []string) []byte {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(Script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("reader exited with %v; stderr=%s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("reader wrote to stderr: %s", stderr.String())
	}
	return stdout.Bytes()
}

// read runs the reader with the harness taken to have started at harness
// (zero = unknown) and decodes its document strictly.
func read(t *testing.T, tr *tree, reader string, harness time.Time) Document {
	t.Helper()
	ms := int64(0)
	if !harness.IsZero() {
		ms = harness.UnixMilli()
	}
	out := runRaw(t, tr.env(), Argv(reader, ms))
	var failure Failure
	if json.Unmarshal(out, &failure) == nil && failure.Error != "" {
		t.Fatalf("reader failed: %s", failure.Error)
	}
	var doc Document
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}
	if !doc.Valid() {
		t.Fatalf("reader wrote a document the control plane would refuse: %s", out)
	}
	return doc
}

// --- Claude Code -------------------------------------------------------------

const hookScript = "../../images/claude-code/pending-question-hook.py"

// claudeHome is the Claude config directory the tailer sees: the parent of
// the projects root, where the registry and the question files live.
func (tr *tree) claudeHome() string { return filepath.Dir(tr.root) }

// questionDir is the session's directory of question files, one per
// AskUserQuestion call.
func (tr *tree) questionDir() string {
	return filepath.Join(tr.claudeHome(), "kyber-pending-question", claudeSession)
}

// questionPath is the file of the call most tests use, "toolu_ask".
func (tr *tree) questionPath() string { return filepath.Join(tr.questionDir(), "toolu_ask.json") }

// registryEntry writes a Claude Code per-process registry file of the shape a
// Kyber agent's harness leaves: interactive, cli, tmux-hosted.
func (tr *tree) registryEntry(pid int, started time.Time, fields obj) {
	tr.t.Helper()
	doc := obj{"pid": pid, "cwd": "/home/kyber/work", "startedAt": started.UnixMilli(), "procStart": "123", "kind": "interactive", "entrypoint": "cli", "tmux": "agent:@0.%0",
		"sessionId": claudeSession, "status": "idle", "statusUpdatedAt": started.UnixMilli()}
	for k, v := range fields {
		if v == nil {
			delete(doc, k)
		} else {
			doc[k] = v
		}
	}
	mustWrite(tr.t, filepath.Join(tr.claudeHome(), "sessions", fmt.Sprintf("%d.json", pid)), jsonLine(tr.t, doc), time.Now())
}

// waiting is the registry state while the question dialog is open (Claude
// Code 2.1.353 and 2.1.358).
func waiting() obj { return obj{"status": "waiting", "waitingFor": "input needed"} }

// questionFile writes what the hook writes for one AskUserQuestion call.
func (tr *tree) questionFile(toolID string, asked time.Time, questions ...any) {
	tr.t.Helper()
	mustWrite(tr.t, filepath.Join(tr.questionDir(), toolID+".json"),
		jsonLine(tr.t, obj{"toolUseId": toolID, "sessionId": claudeSession, "askedAtMs": asked.UnixMilli(), "questions": questions}), time.Time{})
}

// rawQuestionFile writes data as the file of the call "toolu_ask".

func (tr *tree) rawQuestionFile(data string) {
	tr.t.Helper()
	mustWrite(tr.t, tr.questionPath(), data, time.Time{})
}

func option(label, description string) obj { return obj{"label": label, "description": description} }

func colourQuestion() obj {
	return obj{"question": "Which synthetic colour?", "header": "Colour", "multiSelect": false,
		"options": []any{option("Teal", "Pick teal"), option("Plum", "Pick plum")}}
}

var askedAt = base.Add(2 * time.Minute)

// claude reads a tree whose harness started at base, is waiting for input,
// and whose hook captured these questions two minutes later.
func (tr *tree) claude(questions ...any) Document {
	tr.t.Helper()
	tr.registryEntry(4242, base, waiting())
	tr.questionFile("toolu_ask", askedAt, questions...)
	return read(tr.t, tr, "claude-code", base)
}

func wantNotPending(t *testing.T, doc Document) {
	t.Helper()
	if !reflect.DeepEqual(doc, Document{}) {
		t.Fatalf("document = %+v, want nothing pending", doc)
	}
}

// wantOther: the harness is waiting, and nothing about the question is said.
func wantOther(t *testing.T, doc Document) {
	t.Helper()
	if !doc.Pending || doc.Kind != KindOther || doc.ID != "wait-"+claudeSession || doc.AskedAt != "" || len(doc.Questions) != 0 {
		t.Fatalf("document = %+v, want a wait with no question", doc)
	}
}

func wantQuestion(t *testing.T, doc Document, id string) {
	t.Helper()
	if !doc.Pending || doc.Kind != KindQuestion || doc.ID != id || len(doc.Questions) == 0 {
		t.Fatalf("document = %+v, want question %s", doc, id)
	}
}

func TestClaudePendingQuestion(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	doc := tr.claude(colourQuestion())
	want := Document{Pending: true, ID: "toolu_ask", Kind: "question", AskedAt: ts(2 * time.Minute),
		Questions: []Question{{Text: "Which synthetic colour?", Header: "Colour",
			Options: []Option{{Label: "Teal", Description: "Pick teal"}, {Label: "Plum", Description: "Pick plum"}}}}}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("document = %+v\nwant       %+v", doc, want)
	}

	t.Run("several questions and multi-select", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		doc := tr.claude(colourQuestion(), obj{"question": "Which synthetic toppings?", "multiSelect": true, "options": []any{obj{"label": "Basil"}}}, obj{"question": "Anything else?"})
		want := []Question{
			{Text: "Which synthetic colour?", Header: "Colour", Options: []Option{{Label: "Teal", Description: "Pick teal"}, {Label: "Plum", Description: "Pick plum"}}},
			{Index: 1, Text: "Which synthetic toppings?", Options: []Option{{Label: "Basil"}}, MultiSelect: true},
			{Index: 2, Text: "Anything else?", Options: []Option{}},
		}
		if !reflect.DeepEqual(doc.Questions, want) {
			t.Fatalf("questions = %#v\nwant        %#v", doc.Questions, want)
		}
	})

	t.Run("the other persistence layouts", func(t *testing.T) {
		for _, layout := range []string{"overlay/upper/home/kyber", "home"} {
			tr := &tree{t: t, home: t.TempDir(), sub: ".claude/projects"}
			tr.root = filepath.Join(tr.home, layout, tr.sub)
			mustMkdir(t, tr.root)
			wantQuestion(t, tr.claude(colourQuestion()), "toolu_ask")
		}
	})
}

// The registry decides whether anything is pending: only a harness whose
// status is "waiting" is. A question file alone never does: Claude Code does
// not run PostToolUse when the operator dismisses a question (Esc), so the
// file can outlive the dialog.
func TestClaudeRegistryDecides(t *testing.T) {
	requirePython(t)
	for _, tc := range []struct {
		name   string
		fields obj
	}{
		{"idle: answered, or dismissed with Esc", obj{"status": "idle"}},
		{"busy", obj{"status": "busy"}},
		{"idle with a leftover reason", obj{"status": "idle", "waitingFor": "input needed"}},
		{"a status that is not a string", obj{"status": true, "waitingFor": "input needed"}},
		{"no session id", obj{"status": "waiting", "waitingFor": "input needed", "sessionId": nil}},
		{"a path-like session id", obj{"status": "waiting", "waitingFor": "input needed", "sessionId": "../kyber-pending-question/" + claudeSession}},
		{"not the interactive harness", obj{"status": "waiting", "waitingFor": "input needed", "kind": "headless"}},
		{"not hosted in tmux", obj{"status": "waiting", "waitingFor": "input needed", "tmux": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, tc.fields)
			tr.questionFile("toolu_ask", askedAt, colourQuestion())
			wantNotPending(t, read(t, tr, "claude-code", base))
		})
	}
	t.Run("no registry", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("no projects root", func(t *testing.T) {
		tr := &tree{t: t, home: t.TempDir(), sub: ".claude/projects"}
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("a symlinked registry directory", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		outside := newTree(t, ".claude/projects")
		outside.registryEntry(4242, base, waiting())
		if err := os.Symlink(filepath.Join(outside.claudeHome(), "sessions"), filepath.Join(tr.claudeHome(), "sessions")); err != nil {
			t.Fatal(err)
		}
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
}

// The label of the wait varies by Claude Code version ("input needed" on
// 2.1.353 and 2.1.358; "approve <tool>" for a tool dialog in some builds), so
// a trusted question file is the question whatever the label says. Without
// one every wait is reported as kind "other", whatever the label: on
// 2026-12-31 an agent stopped on a permission prompt and the console showed
// nothing to act on, because only "input needed" was reported.
func TestClaudeWaitingLabel(t *testing.T) {
	requirePython(t)
	for _, tc := range []struct {
		name   string
		fields obj
	}{
		{"input needed", waiting()},
		{"no label", obj{"status": "waiting"}},
		{"approve the tool", obj{"status": "waiting", "waitingFor": "approve AskUserQuestion"}},
		{"approve another tool", obj{"status": "waiting", "waitingFor": "approve Bash"}},
		{"a permission prompt", obj{"status": "waiting", "waitingFor": "permission prompt"}},
		{"a goal proposal", obj{"status": "waiting", "waitingFor": "goal proposal"}},
		{"a worker request", obj{"status": "waiting", "waitingFor": "worker request"}},
		{"a sandbox request", obj{"status": "waiting", "waitingFor": "sandbox request"}},
		{"a label that is not a string", obj{"status": "waiting", "waitingFor": 7}},
		{"a label never seen", obj{"status": "waiting", "waitingFor": "something new"}},
	} {
		t.Run(tc.name+", with a question file", func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, tc.fields)
			tr.questionFile("toolu_ask", askedAt, colourQuestion())
			wantQuestion(t, read(t, tr, "claude-code", base), "toolu_ask")
		})
		t.Run(tc.name+", with no question file", func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, tc.fields)
			wantOther(t, read(t, tr, "claude-code", base))
		})
		t.Run(tc.name+", with a question file that is not trusted", func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, tc.fields)
			tr.rawQuestionFile("synthetic garbage {")
			wantOther(t, read(t, tr, "claude-code", base))
		})
	}
}

// One response can carry several AskUserQuestion calls: every hook runs at
// once and the terminal shows the calls in order (measured on Claude Code
// 2.1.353). The question on screen is the trusted file asked earliest.
func TestClaudeSeveralQuestionFiles(t *testing.T) {
	requirePython(t)
	second := obj{"question": "Second synthetic?"}
	text := func(doc Document) string {
		if len(doc.Questions) == 0 {
			return ""
		}
		return doc.Questions[0].Text
	}

	t.Run("two files: the earliest, then the second once the first is answered", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		// Named so that neither directory order nor name order is the answer.
		tr.questionFile("toolu_b_first", askedAt, colourQuestion())
		tr.questionFile("toolu_a_second", askedAt.Add(300*time.Millisecond), second)
		doc := read(t, tr, "claude-code", base)
		wantQuestion(t, doc, "toolu_b_first")
		if text(doc) != "Which synthetic colour?" || doc.AskedAt != ts(2*time.Minute) {
			t.Fatalf("document = %+v", doc)
		}
		// PostToolUse removes the answered call's file; the registry does not change.
		if err := os.Remove(filepath.Join(tr.questionDir(), "toolu_b_first.json")); err != nil {
			t.Fatal(err)
		}
		doc = read(t, tr, "claude-code", base)
		wantQuestion(t, doc, "toolu_a_second")
		if text(doc) != "Second synthetic?" {
			t.Fatalf("document = %+v", doc)
		}
		if err := os.Remove(filepath.Join(tr.questionDir(), "toolu_a_second.json")); err != nil {
			t.Fatal(err)
		}
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("asked in the same millisecond: by name", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		tr.questionFile("toolu_b", askedAt, second)
		tr.questionFile("toolu_a", askedAt, colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_a")
	})
	t.Run("an earlier file that is not trusted is passed over", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		tr.questionFile("toolu_early", askedAt.Add(-time.Second), obj{"question": 7})
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_ask")
	})
	t.Run("only the hook's own files are looked at", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		earlier := jsonLine(t, obj{"toolUseId": "toolu_early", "sessionId": claudeSession, "askedAtMs": askedAt.Add(-time.Second).UnixMilli(), "questions": []any{second}})
		dir := tr.questionDir()
		// A temporary file of the hook's, names of another shape, a file
		// whose name is not its tool-use id, a directory and a symlink.
		mustWrite(t, filepath.Join(dir, ".question-abc123"), earlier, time.Time{})
		mustWrite(t, filepath.Join(dir, "toolu_early.json.tmp"), earlier, time.Time{})
		mustWrite(t, filepath.Join(dir, "toolu_early"), earlier, time.Time{})
		mustWrite(t, filepath.Join(dir, "toolu.early.json"), earlier, time.Time{})
		mustWrite(t, filepath.Join(dir, "toolu_renamed.json"), earlier, time.Time{})
		mustWrite(t, filepath.Join(dir, "toolu_dir.json", "toolu_early.json"), earlier, time.Time{})
		outside := filepath.Join(t.TempDir(), "toolu_early.json")
		mustWrite(t, outside, earlier, time.Time{})
		if err := os.Symlink(outside, filepath.Join(dir, "toolu_early.json")); err != nil {
			t.Fatal(err)
		}
		wantOther(t, read(t, tr, "claude-code", base))
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_ask")
	})
	t.Run("the number of files is bounded", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		for i := 0; i < 16; i++ {
			tr.questionFile(fmt.Sprintf("toolu_%02d", 20-i), askedAt.Add(time.Duration(i)*time.Millisecond), colourQuestion())
		}
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_20")
		// One more than a session can have open: none is trusted.
		tr.questionFile("toolu_99", askedAt.Add(time.Second), colourQuestion())
		wantOther(t, read(t, tr, "claude-code", base))
	})
}

// A question file is matched to the wait the registry reports: one asked
// more than 10 s before the registry's statusUpdatedAt belongs to an earlier
// wait. Measured on Claude Code 2.1.353: askedAtMs is 17-20 ms before
// statusUpdatedAt for a single question and about 300 ms after it for the
// second of two parallel calls.
func TestClaudeQuestionOlderThanTheWait(t *testing.T) {
	requirePython(t)
	status := base.Add(5 * time.Minute)
	waitingSince := func(statusUpdatedAt any) obj {
		return obj{"status": "waiting", "waitingFor": "input needed", "statusUpdatedAt": statusUpdatedAt}
	}
	for _, tc := range []struct {
		name  string
		asked time.Duration // relative to statusUpdatedAt
		want  bool
	}{
		{"20 ms before the status change", -20 * time.Millisecond, true},
		{"300 ms after it", 300 * time.Millisecond, true},
		{"exactly 10 s before it", -10 * time.Second, true},
		{"just over 10 s before it", -10*time.Second - time.Millisecond, false},
		{"minutes before it", -3 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, waitingSince(status.UnixMilli()))
			tr.questionFile("toolu_ask", status.Add(tc.asked), colourQuestion())
			doc := read(t, tr, "claude-code", base)
			if tc.want {
				wantQuestion(t, doc, "toolu_ask")
			} else {
				wantOther(t, doc)
			}
		})
	}
	t.Run("an old file under another label is a wait with no question", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"status": "waiting", "waitingFor": "permission prompt", "statusUpdatedAt": status.UnixMilli()})
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("an old file is passed over for one of this wait", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waitingSince(status.UnixMilli()))
		tr.questionFile("toolu_old", askedAt, colourQuestion())
		tr.questionFile("toolu_new", status.Add(-20*time.Millisecond), colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_new")
	})
	for name, value := range map[string]any{
		"missing":      nil,
		"a string":     ts(5 * time.Minute),
		"a boolean":    true,
		"fractional":   float64(status.UnixMilli()) + 0.5,
		"in seconds":   status.Unix(),
		"zero":         0,
		"far too late": int64(1) << 60,
	} {
		t.Run("the guard is skipped when statusUpdatedAt is "+name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, waitingSince(value))
			tr.questionFile("toolu_ask", askedAt, colourQuestion())
			wantQuestion(t, read(t, tr, "claude-code", base), "toolu_ask")
		})
	}
}

// The session JSONL is not a source any more: Claude Code often writes the
// AskUserQuestion record only once the question has been answered.
func TestClaudeSessionFileIsNotConsulted(t *testing.T) {
	requirePython(t)
	record := jsonLine(t, obj{"type": "user", "isSidechain": false, "timestamp": ts(time.Minute), "message": obj{"role": "user", "content": "synthetic prompt"}}) +
		jsonLine(t, obj{"type": "assistant", "isSidechain": false, "timestamp": ts(2 * time.Minute),
			"message": obj{"id": "msg_1", "role": "assistant", "stop_reason": "tool_use",
				"content": []any{obj{"type": "tool_use", "id": "toolu_in_jsonl", "name": "AskUserQuestion", "input": obj{"questions": []any{colourQuestion()}}}}}})

	t.Run("an unanswered question record while the harness is idle", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		mustWrite(t, tr.sessionPath(), record, time.Now())
		tr.registryEntry(4242, base, nil)
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("an unanswered question record is not used in place of the file", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		mustWrite(t, tr.sessionPath(), record, time.Now())
		tr.registryEntry(4242, base, waiting())
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("no session file at all", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantQuestion(t, tr.claude(colourQuestion()), "toolu_ask")
	})
}

// The harness says it is waiting for input, but there is no question file
// the reader trusts: a wait is reported, without any text.
func TestClaudeWaitingWithoutAUsableQuestionFile(t *testing.T) {
	requirePython(t)
	many := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = option(fmt.Sprintf("Option %d", i), "synthetic")
		}
		return out
	}
	file := func(fields obj) string {
		doc := obj{"toolUseId": "toolu_ask", "sessionId": claudeSession, "askedAtMs": askedAt.UnixMilli(), "questions": []any{colourQuestion()}}
		for k, v := range fields {
			if v == nil {
				delete(doc, k)
			} else {
				doc[k] = v
			}
		}
		return jsonLine(t, doc)
	}
	questions := func(q ...any) string { return file(obj{"questions": q}) }

	t.Run("no question directory", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("no file for the session", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		mustWrite(t, filepath.Join(filepath.Dir(tr.questionDir()), "99999999-2222-3333-4444-555555555555", "toolu_ask.json"), file(obj{"sessionId": "99999999-2222-3333-4444-555555555555"}), time.Time{})
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("a file of the layout with one file per session", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		mustWrite(t, tr.questionDir()+".json", file(nil), time.Time{})
		wantOther(t, read(t, tr, "claude-code", base))
	})

	for _, tc := range []struct{ name, data string }{
		{"not JSON", "synthetic garbage {"},
		{"an empty file", ""},
		{"a JSON list", `[{"toolUseId":"toolu_ask"}]`},
		{"a file over the size ceiling", file(obj{"padding": strings.Repeat("x", 600<<10)})},
		{"another session's file under this name", file(obj{"sessionId": "99999999-2222-3333-4444-555555555555"})},
		{"no session id", file(obj{"sessionId": nil})},
		{"no tool use id", file(obj{"toolUseId": nil})},
		{"another call's tool use id under this name", file(obj{"toolUseId": "toolu_other"})},
		{"an empty tool use id", file(obj{"toolUseId": ""})},
		{"a tool use id with unexpected characters", file(obj{"toolUseId": "toolu/../ask"})},
		{"a tool use id that is not a string", file(obj{"toolUseId": []any{"toolu_ask"}})},
		{"no time", file(obj{"askedAtMs": nil})},
		{"a time that is not a number", file(obj{"askedAtMs": ts(2 * time.Minute)})},
		{"a boolean time", file(obj{"askedAtMs": true})},
		{"a fractional time", file(obj{"askedAtMs": 1.5})},
		{"a time in seconds", file(obj{"askedAtMs": askedAt.Unix()})},
		{"questions missing", file(obj{"questions": nil})},
		{"questions empty", questions()},
		{"questions not a list", file(obj{"questions": obj{"question": "Synthetic?"}})},
		{"a question is not an object", questions("Synthetic?")},
		{"question text missing", questions(obj{"header": "Colour", "options": []any{option("Teal", "x")}})},
		{"question text blank", questions(obj{"question": "   ", "options": []any{}})},
		{"question text not a string", questions(obj{"question": 7})},
		{"question text of unsafe characters only", questions(obj{"question": "\u202e\x00\u2066"})},
		{"header not a string", questions(obj{"question": "Synthetic?", "header": []any{"x"}})},
		{"options not a list", questions(obj{"question": "Synthetic?", "options": "Teal"})},
		{"an option is not an object", questions(obj{"question": "Synthetic?", "options": []any{"Teal"}})},
		{"an option has no label", questions(obj{"question": "Synthetic?", "options": []any{obj{"description": "x"}}})},
		{"an option description is not a string", questions(obj{"question": "Synthetic?", "options": []any{obj{"label": "Teal", "description": 3}}})},
		{"multiSelect not a boolean", questions(obj{"question": "Synthetic?", "multiSelect": "yes"})},
		{"too many questions", questions(colourQuestion(), colourQuestion(), colourQuestion(), colourQuestion(), colourQuestion())},
		{"too many options", questions(obj{"question": "Synthetic?", "options": many(MaxOptions + 1)})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			tr.registryEntry(4242, base, waiting())
			tr.rawQuestionFile(tc.data)
			wantOther(t, read(t, tr, "claude-code", base))
		})
	}

	t.Run("a symlinked question file is refused", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		outside := filepath.Join(t.TempDir(), "outside.json")
		mustWrite(t, outside, file(nil), time.Time{})
		mustMkdir(t, filepath.Dir(tr.questionPath()))
		if err := os.Symlink(outside, tr.questionPath()); err != nil {
			t.Fatal(err)
		}
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("a symlinked question directory is refused", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, claudeSession, "toolu_ask.json"), file(nil), time.Time{})
		if err := os.Symlink(outside, filepath.Dir(tr.questionDir())); err != nil {
			t.Fatal(err)
		}
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("a symlinked session directory is refused", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, "toolu_ask.json"), file(nil), time.Time{})
		mustMkdir(t, filepath.Dir(tr.questionDir()))
		if err := os.Symlink(outside, tr.questionDir()); err != nil {
			t.Fatal(err)
		}
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("a fifo named like the question file does not hang the reader", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		mustMkdir(t, filepath.Dir(tr.questionPath()))
		if err := exec.Command("mkfifo", tr.questionPath()).Run(); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		wantOther(t, read(t, tr, "claude-code", base))
	})
}

// Text the operator will read must not carry characters that hide or
// reorder what is displayed. The hook removes them; the reader does not
// rely on that.
func TestClaudeUnsafeCharactersAreRemoved(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	// C0 (NUL, ESC, CR), DEL, C1 (U+0085, U+009B), bidi overrides and
	// isolates. Newline and tab stay.
	dirty := func(s string) string {
		return "\x00\x1b[31m" + s + "\r\x7f\u0085\u009b\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069 end"
	}
	q := obj{"question": dirty("Line one\n\ttabbed"), "header": dirty("Head"), "options": []any{option(dirty("Label"), dirty("Describe"))}}
	tr.registryEntry(4242, base, waiting())
	line := jsonLine(t, obj{"toolUseId": "toolu_ask", "sessionId": claudeSession, "askedAtMs": askedAt.UnixMilli(), "questions": []any{q}})
	// A lone surrogate cannot be written by encoding/json; put the escape in.
	tr.rawQuestionFile(strings.Replace(line, "Line one", `Line \ud800one\udfff`, 1))
	doc := read(t, tr, "claude-code", base)
	want := []Question{{Text: "[31mLine one\n\ttabbed end", Header: "[31mHead end", Options: []Option{{Label: "[31mLabel end", Description: "[31mDescribe end"}}}}
	if !doc.Pending || !reflect.DeepEqual(doc.Questions, want) {
		t.Fatalf("questions = %#v\nwant        %#v", doc.Questions, want)
	}

	t.Run("the limit applies after removal", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		text := strings.Repeat("\u202e", 50) + strings.Repeat("é", MaxHeaderRunes)
		doc := tr.claude(obj{"question": "Synthetic?", "header": text})
		if !doc.Pending || doc.Questions[0].Header != strings.Repeat("é", MaxHeaderRunes) {
			t.Fatalf("header = %q", doc.Questions[0].Header)
		}
	})

	t.Run("the largest accepted call, with over-long strings cut", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		long := func(n int) string { return strings.Repeat("é", n) }
		options := make([]any, MaxOptions-1)
		for i := range options {
			options[i] = option(fmt.Sprintf("Option %d", i), "synthetic")
		}
		q := obj{"question": "  " + long(MaxTextRunes+500), "header": long(MaxHeaderRunes + 5), "multiSelect": true,
			"options": append(options, option(long(MaxLabelRunes+1), long(MaxDescriptionRunes+1)))}
		doc := tr.claude(q, q, q, q)
		if !doc.Pending || len(doc.Questions) != MaxQuestions {
			t.Fatalf("document pending=%v questions=%d", doc.Pending, len(doc.Questions))
		}
		got := doc.Questions[3]
		last := got.Options[MaxOptions-1]
		if got.Text != long(MaxTextRunes) || got.Header != long(MaxHeaderRunes) || len(got.Options) != MaxOptions || last.Label != long(MaxLabelRunes) || last.Description != long(MaxDescriptionRunes) {
			t.Fatalf("strings were not cut to their limits: text %d header %d options %d label %d description %d runes",
				len([]rune(got.Text)), len([]rune(got.Header)), len(got.Options), len([]rune(last.Label)), len([]rune(last.Description)))
		}
	})
}

// A question file is trusted only when the harness process that is running
// now wrote it.
func TestClaudeHarnessStart(t *testing.T) {
	requirePython(t)
	t.Run("asked by the running harness", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base.Add(time.Minute), waiting())
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_ask")
	})
	t.Run("a file older than the harness process, which is waiting", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base.Add(10*time.Minute), waiting())
		tr.questionFile("toolu_stale", askedAt, colourQuestion())
		wantOther(t, read(t, tr, "claude-code", base))
	})
	t.Run("a file older than the harness process, which is not waiting", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base.Add(10*time.Minute), nil)
		tr.questionFile("toolu_stale", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("the registry entry predates the container", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base.Add(10*time.Minute)))
	})
	t.Run("container start unknown", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", time.Time{}))
	})
}

// Which harness process the operator's terminal shows.
func TestClaudeRegistryEntries(t *testing.T) {
	requirePython(t)
	const otherSession = "99999999-2222-3333-4444-555555555555"

	t.Run("two entries that name different sessions", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		tr.registryEntry(4343, base.Add(time.Minute), obj{"sessionId": otherSession, "status": "waiting", "waitingFor": "input needed"})
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("an entry left by a process from before this container is ignored", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4141, base.Add(-time.Hour), obj{"sessionId": otherSession, "status": "waiting", "waitingFor": "input needed"})
		tr.registryEntry(4242, base, waiting())
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_ask")
	})
	t.Run("a resumed relaunch: the newest process of the session is the live one", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting()) // killed while asking
		tr.registryEntry(4343, base.Add(5*time.Minute), nil)
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base))

		tr.registryEntry(4343, base.Add(5*time.Minute), waiting())
		// The dead process's question is older than the live process.
		wantOther(t, read(t, tr, "claude-code", base))

		tr.questionFile("toolu_new", base.Add(6*time.Minute), colourQuestion())
		wantQuestion(t, read(t, tr, "claude-code", base), "toolu_new")
	})
	t.Run("two processes of one session started at the same instant", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, waiting())
		tr.registryEntry(4343, base, nil)
		tr.questionFile("toolu_ask", askedAt, colourQuestion())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
}

// The real hook and the real reader, end to end: what one writes the other
// reads. Then a dismissed question (Esc): Claude Code runs no PostToolUse,
// the registry goes idle and the file stays until the next prompt.
func TestClaudeHookAndReaderTogether(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	started := time.Now().Add(-time.Minute)
	hook := func(mode string, payload obj) {
		t.Helper()
		payload["session_id"] = claudeSession
		cmd := exec.Command(Interpreter, "-I", "-B", hookScript, mode)
		cmd.Env = []string{"HOME=" + filepath.Dir(tr.claudeHome()), "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(jsonLine(t, payload))
		if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("hook %s: %v, output %q", mode, err, out)
		}
	}
	ask := func(toolID string) obj {
		return obj{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_use_id": toolID, "tool_input": obj{"questions": []any{colourQuestion()}}}
	}

	// Asked: the dialog is open.
	hook("pre", ask("toolu_first"))
	tr.registryEntry(4242, started, waiting())
	doc := read(t, tr, "claude-code", started)
	wantQuestion(t, doc, "toolu_first")
	if doc.Questions[0].Text != "Which synthetic colour?" || len(doc.Questions[0].Options) != 2 || doc.Questions[0].Options[0].Description != "Pick teal" {
		t.Fatalf("questions = %+v", doc.Questions)
	}

	// Dismissed with Esc: no PostToolUse, the registry goes idle.
	tr.registryEntry(4242, started, nil)
	if _, err := os.Lstat(filepath.Join(tr.questionDir(), "toolu_first.json")); err != nil {
		t.Fatalf("fixture: the dismissed question's file should still be there: %v", err)
	}
	wantNotPending(t, read(t, tr, "claude-code", started))

	// The operator's next prompt clears the file, so a later wait that is
	// not that question is never shown as it.
	hook("prompt", obj{"hook_event_name": "UserPromptSubmit", "prompt": "synthetic prompt"})
	tr.registryEntry(4242, started, waiting())
	wantOther(t, read(t, tr, "claude-code", started))

	// A new question, then its answer.
	hook("pre", ask("toolu_second"))
	wantQuestion(t, read(t, tr, "claude-code", started), "toolu_second")
	hook("post", obj{"hook_event_name": "PostToolUse", "tool_name": "AskUserQuestion", "tool_use_id": "toolu_second"})
	tr.registryEntry(4242, started, nil)
	wantNotPending(t, read(t, tr, "claude-code", started))

	// The end of a turn clears as well.
	hook("pre", ask("toolu_third"))
	hook("stop", obj{"hook_event_name": "Stop"})
	tr.registryEntry(4242, started, waiting())
	wantOther(t, read(t, tr, "claude-code", started))

	// Two calls in one response: both hooks run before the first dialog is
	// answered. The first is on screen, then the second.
	hook("pre", ask("toolu_z_fourth"))
	time.Sleep(5 * time.Millisecond)
	hook("pre", ask("toolu_a_fifth"))
	wantQuestion(t, read(t, tr, "claude-code", started), "toolu_z_fourth")
	hook("post", obj{"hook_event_name": "PostToolUse", "tool_name": "AskUserQuestion", "tool_use_id": "toolu_z_fourth"})
	wantQuestion(t, read(t, tr, "claude-code", started), "toolu_a_fifth")
	hook("post", obj{"hook_event_name": "PostToolUse", "tool_name": "AskUserQuestion", "tool_use_id": "toolu_a_fifth"})
	wantOther(t, read(t, tr, "claude-code", started))
}

// --- Codex -------------------------------------------------------------------

func codexLine(t *testing.T, at, kind string, payload obj) string {
	return jsonLine(t, obj{"timestamp": at, "type": kind, "payload": payload})
}

func codexUserMessage(t *testing.T, at, text string) string {
	return codexLine(t, at, "event_msg", obj{"type": "user_message", "message": text})
}

// codexAsk is the three lines Codex writes for request_user_input_async,
// followed by the sleep the model then makes while the turn stays open.
func codexAsk(t *testing.T, at time.Duration, callID string, questions []any) string {
	args, _ := json.Marshal(obj{"questions": questions})
	return codexLine(t, ts(at), "response_item", obj{"type": "function_call", "status": "completed", "id": "fc_1", "name": "request_user_input_async", "arguments": string(args), "call_id": callID}) +
		codexLine(t, ts(at), "event_msg", obj{"type": "item_completed", "thread_id": "th", "turn_id": "tu",
			"item":          obj{"type": "AgentMessage", "id": callID, "content": []any{obj{"type": "Text", "text": "synthetic rendering"}}, "phase": "final_answer", "delivery": "async", "questions": questions},
			"started_at_ms": base.Add(at).UnixMilli() - 1, "completed_at_ms": base.Add(at).UnixMilli()}) +
		codexLine(t, ts(at), "response_item", obj{"type": "function_call_output", "id": "fco_1", "call_id": callID, "output": `{"accepted":true}`}) +
		codexLine(t, ts(at), "response_item", obj{"type": "function_call", "status": "completed", "name": "sleep", "namespace": "clock", "arguments": `{"duration_ms":3600000}`})
}

// answerCanary stands in for what the operator answered. The reader must not
// print it.
const answerCanary = "SYNTHETIC-ANSWER-must-not-be-printed"

// codexReplyText is the text Codex records for one answer given through its
// answer screen (captured on 0.179.0).
func codexReplyText(t *testing.T, callID string, index int, question string) string {
	ref, _ := json.Marshal([]any{"request_user_input_async", callID, index})
	body, _ := json.Marshal([]any{obj{"answer": answerCanary, "question": question, "questionItemId": string(ref)}})
	return "<send_user_message_question_reply>\n" + string(body) + "\n</send_user_message_question_reply>"
}

func codexReplyItem(t *testing.T, at time.Duration, text string) string {
	return codexLine(t, ts(at), "response_item", obj{"type": "message", "role": "user", "content": []any{obj{"type": "input_text", "text": text}}})
}

// codexTyped is the event Codex writes for a message submitted while a
// question is open, and for an answer given through the answer screen: the
// item carries the submitted text (shape captured on a real 0.179.0 agent).
func codexTyped(t *testing.T, at time.Duration, text string) string {
	return codexLine(t, ts(at), "event_msg", obj{"type": "item_completed", "item": obj{"type": "UserMessage",
		"client_id": "synthetic-client", "id": "synthetic", "content": []any{obj{"type": "text", "text": text}}}})
}

// codexSubmitted is the two lines of anything submitted while a question is
// open: the response item and the event, both with the text.
func codexSubmitted(t *testing.T, at time.Duration, text string) string {
	return codexReplyItem(t, at, text) + codexTyped(t, at, text)
}

// codexReply is the two lines of one answer through the answer screen.
func codexReply(t *testing.T, at time.Duration, callID string, index int, question string) string {
	return codexSubmitted(t, at, codexReplyText(t, callID, index, question))
}

func codexTwoQuestions() []any {
	return []any{obj{"title": "Which synthetic pet?", "options": []any{"Cat", "Dog"}}, obj{"title": "Which synthetic drink?", "options": []any{"Tea", "Coffee"}}}
}

func codexQuestions() []any {
	return []any{obj{"title": "Which synthetic shape?", "options": []any{"Circle", "Square", "Triangle"}}}
}

func (tr *tree) codex(lines ...string) Document {
	tr.t.Helper()
	mustWrite(tr.t, tr.rolloutPath(), strings.Join(lines, ""), time.Now())
	return read(tr.t, tr, "codex", base)
}

func TestCodexPendingQuestion(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".codex/sessions")
	doc := tr.codex(
		codexLine(t, ts(0), "session_meta", obj{"id": "th"}),
		codexUserMessage(t, ts(time.Minute), "synthetic prompt"),
		codexAsk(t, 2*time.Minute, "call_0123456789abcdef", codexQuestions()),
	)
	want := Document{Pending: true, ID: "call_0123456789abcdef", Kind: "question", AskedAt: ts(2 * time.Minute),
		Questions: []Question{{Text: "Which synthetic shape?", Options: []Option{{Label: "Circle"}, {Label: "Square"}, {Label: "Triangle"}}}}}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("document = %+v\nwant       %+v", doc, want)
	}
}

func TestCodexAnsweredAndEdgeCases(t *testing.T) {
	requirePython(t)
	t.Run("answered: a later user message", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		wantNotPending(t, tr.codex(
			codexUserMessage(t, ts(time.Minute), "synthetic prompt"),
			codexAsk(t, 2*time.Minute, "call_a", codexQuestions()),
			codexUserMessage(t, ts(3*time.Minute), "Square"),
			codexLine(t, ts(3*time.Minute), "event_msg", obj{"type": "agent_message", "message": "synthetic reply"}),
		))
	})
	t.Run("closed: the turn ended after the question", func(t *testing.T) {
		for _, kind := range []string{"task_complete", "turn_aborted"} {
			tr := newTree(t, ".codex/sessions")
			wantNotPending(t, tr.codex(
				codexUserMessage(t, ts(time.Minute), "synthetic prompt"),
				codexAsk(t, 2*time.Minute, "call_a", codexQuestions()),
				codexLine(t, ts(3*time.Minute), "event_msg", obj{"type": kind}),
			))
		}
	})
	t.Run("answered: a message typed while the question was open", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		wantNotPending(t, tr.codex(
			codexUserMessage(t, ts(time.Minute), "synthetic prompt"),
			codexAsk(t, 2*time.Minute, "call_a", codexQuestions()),
			codexLine(t, ts(3*time.Minute), "event_msg", obj{"type": "item_completed", "item": obj{"type": "UserMessage", "id": "synthetic"}}),
		))
	})
	t.Run("the last question counts", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		doc := tr.codex(
			codexAsk(t, 2*time.Minute, "call_a", codexQuestions()),
			codexUserMessage(t, ts(3*time.Minute), "Square"),
			codexAsk(t, 4*time.Minute, "call_b", []any{obj{"title": "First synthetic?"}, obj{"title": "Second synthetic?", "options": []any{"Yes", "No"}}}),
		)
		if !doc.Pending || doc.ID != "call_b" || len(doc.Questions) != 2 || doc.Questions[0].Options == nil || len(doc.Questions[0].Options) != 0 || len(doc.Questions[1].Options) != 2 {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("a synchronous item is not a pending question", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		wantNotPending(t, tr.codex(codexLine(t, ts(2*time.Minute), "event_msg", obj{"type": "item_completed",
			"item": obj{"type": "AgentMessage", "id": "call_s", "delivery": "sync", "questions": codexQuestions()}, "completed_at_ms": base.Add(2 * time.Minute).UnixMilli()})))
	})
	t.Run("a response item that quotes an event is not an event", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		quoted := codexLine(t, ts(3*time.Minute), "response_item", obj{"type": "function_call_output", "output": `{"type":"event_msg","payload":{"type":"user_message"}}`})
		if doc := tr.codex(codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), quoted); !doc.Pending {
			t.Fatal("quoted text was read as the operator's reply")
		}
	})
	for _, tc := range []struct {
		name      string
		questions []any
		id        string
	}{
		{"an option that is not a string", []any{obj{"title": "Synthetic?", "options": []any{obj{"label": "Circle"}}}}, "call_a"},
		{"a question with no title", []any{obj{"options": []any{"Circle"}}}, "call_a"},
		{"too many questions", []any{obj{"title": "1"}, obj{"title": "2"}, obj{"title": "3"}, obj{"title": "4"}, obj{"title": "5"}}, "call_a"},
		{"an id with unexpected characters", codexQuestions(), "call a"},
	} {
		t.Run("malformed: "+tc.name, func(t *testing.T) {
			tr := newTree(t, ".codex/sessions")
			wantNotPending(t, tr.codex(codexAsk(t, 2*time.Minute, tc.id, tc.questions)))
		})
	}
	t.Run("asked before the container started", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		mustWrite(t, tr.rolloutPath(), codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), time.Now())
		wantNotPending(t, read(t, tr, "codex", base.Add(10*time.Minute)))
	})
	t.Run("only the newest rollout is read", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		mustWrite(t, tr.rolloutPath(), codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), time.Now().Add(-time.Hour))
		newer := filepath.Join(tr.root, "2026", "12", "29", "rollout-2026-12-29T01-00-00-01a2bed3-0000-7000-8000-000000000002.jsonl")
		mustWrite(t, newer, codexUserMessage(t, ts(30*time.Minute), "synthetic prompt"), time.Now())
		wantNotPending(t, read(t, tr, "codex", base))
	})
	t.Run("no rollout", func(t *testing.T) {
		wantNotPending(t, read(t, newTree(t, ".codex/sessions"), "codex", base))
	})
	t.Run("a symlinked rollout is refused", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		outside := filepath.Join(t.TempDir(), "outside.jsonl")
		mustWrite(t, outside, codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), time.Now())
		mustMkdir(t, filepath.Dir(tr.rolloutPath()))
		if err := os.Symlink(outside, tr.rolloutPath()); err != nil {
			t.Fatal(err)
		}
		wantNotPending(t, read(t, tr, "codex", base))
	})
	t.Run("a symlinked day directory is refused", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		outside := filepath.Join(t.TempDir(), "day")
		mustWrite(t, filepath.Join(outside, filepath.Base(tr.rolloutPath())), codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), time.Now())
		mustMkdir(t, filepath.Dir(filepath.Dir(tr.rolloutPath())))
		if err := os.Symlink(outside, filepath.Dir(tr.rolloutPath())); err != nil {
			t.Fatal(err)
		}
		wantNotPending(t, read(t, tr, "codex", base))
	})
	t.Run("a Claude Code reader does not read Codex files", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		mustWrite(t, tr.rolloutPath(), codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), time.Now())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
}

// Codex takes one answer at a time through its answer screen. The question
// stays pending until every index is answered, and only the unanswered ones
// are listed.
func TestCodexAnsweredOneAtATime(t *testing.T) {
	requirePython(t)
	pet := Question{Index: 0, Text: "Which synthetic pet?", Options: []Option{{Label: "Cat"}, {Label: "Dog"}}}
	drink := Question{Index: 1, Text: "Which synthetic drink?", Options: []Option{{Label: "Tea"}, {Label: "Coffee"}}}
	ask := func(t *testing.T) string { return codexAsk(t, 2*time.Minute, "call_two", codexTwoQuestions()) }
	// A model message between the answers: Codex goes on working.
	working := func(t *testing.T) string {
		return codexLine(t, ts(3*time.Minute), "event_msg", obj{"type": "agent_message", "message": "synthetic"}) +
			codexLine(t, ts(3*time.Minute), "response_item", obj{"type": "message", "role": "assistant", "content": []any{obj{"type": "output_text", "text": "synthetic"}}})
	}
	for _, tc := range []struct {
		name  string
		lines func(t *testing.T) []string
		want  []Question // nil: not pending
	}{
		{"nothing answered", func(t *testing.T) []string { return []string{ask(t)} }, []Question{pet, drink}},
		{"the first answered", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), working(t)}
		}, []Question{drink}},
		{"the second answered first", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 1, "Which synthetic drink?")}
		}, []Question{pet}},
		{"the event before its response item", func(t *testing.T) []string {
			text := codexReplyText(t, "call_two", 0, "Which synthetic pet?")
			return []string{ask(t), codexTyped(t, 3*time.Minute, text), codexReplyItem(t, 3*time.Minute, text)}
		}, []Question{drink}},
		{"only the event is written yet", func(t *testing.T) []string {
			return []string{ask(t), codexTyped(t, 3*time.Minute, codexReplyText(t, "call_two", 0, "Which synthetic pet?"))}
		}, []Question{drink}},
		{"only the response item is written yet", func(t *testing.T) []string {
			return []string{ask(t), codexReplyItem(t, 3*time.Minute, codexReplyText(t, "call_two", 0, "Which synthetic pet?"))}
		}, []Question{drink}},
		{"both answered", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), working(t), codexReply(t, 4*time.Minute, "call_two", 1, "Which synthetic drink?")}
		}, nil},
		{"both answered in one reply", func(t *testing.T) []string {
			ref := func(index int) string {
				b, _ := json.Marshal([]any{"request_user_input_async", "call_two", index})
				return string(b)
			}
			body, _ := json.Marshal([]any{obj{"answer": answerCanary, "questionItemId": ref(0)}, obj{"answer": answerCanary, "questionItemId": ref(1)}})
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, "<send_user_message_question_reply>\n"+string(body)+"\n</send_user_message_question_reply>")}
		}, nil},
		// The scenario the reader got wrong: the reply's own event carries
		// the reply text, so nothing is left over to account for the typed
		// message with.
		{"one answered, then a typed message", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), working(t),
				codexSubmitted(t, 4*time.Minute, "never mind")}
		}, nil},
		{"a typed message, then one answered", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, "never mind"),
				codexReply(t, 4*time.Minute, "call_two", 0, "Which synthetic pet?")}
		}, nil},
		{"a typed message alone", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, "never mind")}
		}, nil},
		{"a typed message whose event has no text", func(t *testing.T) []string {
			return []string{ask(t), codexLine(t, ts(3*time.Minute), "event_msg", obj{"type": "item_completed", "item": obj{"type": "UserMessage", "id": "synthetic", "content": []any{obj{"type": "image"}}}})}
		}, nil},
		{"a reply with a second text part that is not one", func(t *testing.T) []string {
			return []string{ask(t), codexLine(t, ts(3*time.Minute), "event_msg", obj{"type": "item_completed", "item": obj{"type": "UserMessage", "id": "synthetic",
				"content": []any{obj{"type": "text", "text": codexReplyText(t, "call_two", 0, "Which synthetic pet?")}, obj{"type": "text", "text": "and another thing"}}}})}
		}, nil},
		{"one answered, then an ordinary prompt event", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), codexUserMessage(t, ts(4*time.Minute), "never mind")}
		}, nil},
		{"one answered, then the turn ended", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), codexLine(t, ts(4*time.Minute), "event_msg", obj{"type": "task_complete"})}
		}, nil},
		{"a reply that cannot be read", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, "<send_user_message_question_reply>\n[{\"answer\": \"x\"\n</send_user_message_question_reply>")}
		}, nil},
		{"a reply that cannot be read, in the event only", func(t *testing.T) []string {
			return []string{ask(t), codexTyped(t, 3*time.Minute, "<send_user_message_question_reply>\n[{\"answer\": \"x\"\n</send_user_message_question_reply>")}
		}, nil},
		{"a reply with no closing tag", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, "<send_user_message_question_reply>\n[]")}
		}, nil},
		{"a reply naming another tool", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, `<send_user_message_question_reply>[{"questionItemId":"[\"other_tool\",\"call_two\",0]"}]</send_user_message_question_reply>`)}
		}, nil},
		{"a reply with an index that is not a number", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, `<send_user_message_question_reply>[{"questionItemId":"[\"request_user_input_async\",\"call_two\",\"0\"]"}]</send_user_message_question_reply>`)}
		}, nil},
		// What it answered is not this question: the operator submitted
		// something else, which is what closes a question.
		{"a reply to another call closes it", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_earlier", 0, "Which synthetic pet?")}
		}, nil},
		{"one answered, then a reply to another call", func(t *testing.T) []string {
			return []string{ask(t), codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), codexReply(t, 4*time.Minute, "call_earlier", 1, "Which synthetic drink?")}
		}, nil},
		{"a reply before the question does not answer it", func(t *testing.T) []string {
			return []string{codexReply(t, time.Minute, "call_two", 0, "Which synthetic pet?"), ask(t)}
		}, []Question{pet, drink}},
		{"a tool output that quotes a reply is not a reply", func(t *testing.T) []string {
			return []string{ask(t), codexLine(t, ts(3*time.Minute), "response_item", obj{"type": "function_call_output", "output": codexReplyText(t, "call_two", 0, "Which synthetic pet?")})}
		}, []Question{pet, drink}},
		{"a model message that quotes a reply is not a reply", func(t *testing.T) []string {
			return []string{ask(t), codexLine(t, ts(3*time.Minute), "response_item", obj{"type": "message", "role": "assistant", "content": []any{obj{"type": "output_text", "text": codexReplyText(t, "call_two", 0, "Which synthetic pet?")}}})}
		}, []Question{pet, drink}},
		{"a typed message that quotes the tag closes it", func(t *testing.T) []string {
			return []string{ask(t), codexSubmitted(t, 3*time.Minute, "what is <send_user_message_question_reply>?")}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".codex/sessions")
			doc := tr.codex(tc.lines(t)...)
			if tc.want == nil {
				wantNotPending(t, doc)
				return
			}
			if !doc.Pending || doc.ID != "call_two" || !reflect.DeepEqual(doc.Questions, tc.want) {
				t.Fatalf("document = %+v\nwant questions %+v", doc, tc.want)
			}
		})
	}
	t.Run("a single question answered through the answer screen", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		wantNotPending(t, tr.codex(codexAsk(t, 2*time.Minute, "call_a", codexQuestions()), codexReply(t, 3*time.Minute, "call_a", 0, "Which synthetic shape?")))
	})
	t.Run("the answer is not printed", func(t *testing.T) {
		tr := newTree(t, ".codex/sessions")
		mustWrite(t, tr.rolloutPath(), ask(t)+codexReply(t, 3*time.Minute, "call_two", 0, "Which synthetic pet?"), time.Now())
		out := runRaw(t, tr.env(), Argv("codex", base.UnixMilli()))
		if bytes.Contains(out, []byte(answerCanary)) || !bytes.Contains(out, []byte(`"index": 1`)) && !bytes.Contains(out, []byte(`"index":1`)) {
			t.Fatalf("reader output: %s", out)
		}
	})
}

// --- the program and its argv --------------------------------------------------

func TestReaderRefusesUnexpectedArguments(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	for _, argv := range [][]string{
		{Interpreter, "-I", "-B", "-"},
		{Interpreter, "-I", "-B", "-", "question"},
		{Interpreter, "-I", "-B", "-", "question", "claude-code"},
		{Interpreter, "-I", "-B", "-", "question", "hermes", "0"},
		{Interpreter, "-I", "-B", "-", "question", "claude-code", "-1"},
		{Interpreter, "-I", "-B", "-", "question", "claude-code", "0", "extra"},
		// The subagent reader's own modes are not reachable through this program.
		{Interpreter, "-I", "-B", "-", "list", "0"},
		{Interpreter, "-I", "-B", "-", "steps", "ab12", "0"},
		{Interpreter, "-I", "-B", "-", "question", "../x", "0"},
	} {
		if out := strings.TrimSpace(string(runRaw(t, tr.env(), argv))); out != `{"error":"invalid_arguments"}` {
			t.Errorf("argv %v: %s", argv[4:], out)
		}
	}
}

func TestReaderWritesNothing(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	tr.registryEntry(4242, base, waiting())
	tr.questionFile("toolu_ask", askedAt, colourQuestion())
	snapshot := func() map[string]string {
		seen := map[string]string{}
		err := filepath.Walk(tr.home, func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			seen[p] = fmt.Sprintf("%v %d %v", info.Mode(), info.Size(), info.ModTime().UnixNano())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return seen
	}
	before := snapshot()
	if doc := read(t, tr, "claude-code", base); !doc.Pending {
		t.Fatal("fixture is not pending")
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("the reader changed the agent disk:\nbefore %v\nafter  %v", before, after)
	}
}

func TestScriptAndArgv(t *testing.T) {
	// The program is the subagent reader's library plus this package's entry
	// point: one entry point, and the shared hardening present.
	if n := strings.Count(Script, `if __name__ == "__main__":`); n != 1 {
		t.Fatalf("Script has %d entry points, want 1", n)
	}
	for _, shared := range []string{"def open_regular(", "def lines_backwards(", "def registry_entries(", "O_NOFOLLOW", "TRANSCRIPT_ROOTFS_ROOT"} {
		if !strings.Contains(Script, shared) {
			t.Errorf("Script lacks the shared reader's %q", shared)
		}
	}
	for _, write := range []string{`"w"`, `"a"`, "O_WRONLY", "O_RDWR", "O_CREAT", "os.remove", "os.unlink", "os.rename", "subprocess", "socket"} {
		if strings.Contains(questionScript, write) {
			t.Errorf("question.py contains %q; the reader must only read", write)
		}
	}

	if got := strings.Join(Argv("claude-code", 1700000000123), " "); got != "python3 -I -B - question claude-code 1700000000123" {
		t.Errorf("Argv = %q", got)
	}
	for _, ms := range []int64{-1, 1 << 62} {
		if got := Argv(readerCodex, ms); got[len(got)-1] != "0" {
			t.Errorf("Argv(%d) passed %q, want 0 (unknown)", ms, got[len(got)-1])
		}
	}
	// Claude Code and Codex are served; both were verified on real agents.
	for runtimeID, want := range map[string]string{"claude-code": "claude-code", "codex": "codex", "CODEX": "", "hermes": "", "": "", "CLAUDE-CODE": ""} {
		got, ok := ReaderFor(runtimeID)
		if got != want || ok != (want != "") {
			t.Errorf("ReaderFor(%q) = %q, %v", runtimeID, got, ok)
		}
	}
}

func TestDocumentValid(t *testing.T) {
	good := Document{Pending: true, ID: "toolu_01Ab-_", Kind: "question", AskedAt: "2026-12-28T20:11:30.704Z",
		Questions: []Question{{Text: "Synthetic?", Options: []Option{}}}}
	if !good.Valid() || !(Document{}).Valid() {
		t.Fatal("a document the reader writes was refused")
	}
	// Codex lists only what is still unanswered, under its native index.
	partial := good
	partial.Questions = []Question{{Index: 1, Text: "Second?", Options: []Option{}}, {Index: 3, Text: "Fourth?", Options: []Option{}}}
	if !partial.Valid() {
		t.Fatal("a document listing only the unanswered questions was refused")
	}
	other := Document{Pending: true, ID: "wait-11111111-2222-3333-4444-555555555555", Kind: "other"}
	withTime, emptyList := other, other
	withTime.AskedAt = good.AskedAt
	emptyList.Questions = []Question{}
	if !other.Valid() || !withTime.Valid() || !emptyList.Valid() {
		t.Fatal("a wait with no question was refused")
	}
	for name, d := range map[string]Document{
		"other, not pending": {ID: other.ID, Kind: "other"},
		"other, no id":       {Pending: true, Kind: "other"},
		"other, bad id":      {Pending: true, ID: "wait/../x", Kind: "other"},
		"other, bad time":    {Pending: true, ID: other.ID, Kind: "other", AskedAt: "yesterday"},
		"other, a question":  {Pending: true, ID: other.ID, Kind: "other", Questions: good.Questions},
		"no kind":            {Pending: true, ID: other.ID},
	} {
		if d.Valid() {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, mutate := range map[string]func(*Document){
		"not pending with a question": func(d *Document) { d.Pending = false },
		"no id":                       func(d *Document) { d.ID = "" },
		"path-like id":                func(d *Document) { d.ID = "../x" },
		"kind other with questions":   func(d *Document) { d.Kind = "other" },
		"unknown kind":                func(d *Document) { d.Kind = "permission" },
		"no time":                     func(d *Document) { d.AskedAt = "" },
		"bad time":                    func(d *Document) { d.AskedAt = "yesterday" },
		"no questions":                func(d *Document) { d.Questions = nil },
		"too many questions":          func(d *Document) { d.Questions = make([]Question, MaxQuestions+1) },
		"empty text":                  func(d *Document) { d.Questions[0].Text = "" },
		"long text":                   func(d *Document) { d.Questions[0].Text = strings.Repeat("x", MaxTextRunes+1) },
		"long header":                 func(d *Document) { d.Questions[0].Header = strings.Repeat("x", MaxHeaderRunes+1) },
		"missing options":             func(d *Document) { d.Questions[0].Options = nil },
		"too many options":            func(d *Document) { d.Questions[0].Options = make([]Option, MaxOptions+1) },
		"empty label":                 func(d *Document) { d.Questions[0].Options = []Option{{}} },
		"index out of range":          func(d *Document) { d.Questions[0].Index = MaxQuestions },
		"negative index":              func(d *Document) { d.Questions[0].Index = -1 },
		"index repeated": func(d *Document) {
			d.Questions = append(d.Questions, Question{Text: "Second?", Options: []Option{}})
		},
		"indexes out of order": func(d *Document) {
			d.Questions[0].Index = 2
			d.Questions = append(d.Questions, Question{Index: 1, Text: "Second?", Options: []Option{}})
		},
		"long description": func(d *Document) {
			d.Questions[0].Options = []Option{{Label: "x", Description: strings.Repeat("x", MaxDescriptionRunes+1)}}
		},
	} {
		d := good
		d.Questions = []Question{{Text: "Synthetic?", Options: []Option{}}}
		mutate(&d)
		if d.Valid() {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A prompt document is what the control plane builds from a screen read
// (kyber-screen-prompt), never the reader's output.
func TestDocumentValidPrompt(t *testing.T) {
	good := func() Document {
		return Document{Pending: true, ID: "screen-0123456789abcdef", Kind: KindPrompt, Questions: []Question{{
			Text: "Synthetic title?", Detail: "Synthetic detail.\nSecond paragraph.",
			Options: []Option{{Label: "No"}, {Label: "Yes"}}}}}
	}
	if !good().Valid() {
		t.Fatal("a prompt document was refused")
	}
	noDetail := good()
	noDetail.Questions[0].Detail = ""
	if !noDetail.Valid() {
		t.Fatal("a prompt without detail was refused")
	}
	for name, mutate := range map[string]func(*Document){
		"not pending":         func(d *Document) { d.Pending = false },
		"a question's id":     func(d *Document) { d.ID = "toolu_01Ab" },
		"short hash":          func(d *Document) { d.ID = "screen-0123" },
		"upper-case hash":     func(d *Document) { d.ID = "screen-0123456789ABCDEF" },
		"a time":              func(d *Document) { d.AskedAt = "2026-12-28T20:11:30.704Z" },
		"no question":         func(d *Document) { d.Questions = nil },
		"two questions":       func(d *Document) { d.Questions = append(d.Questions, d.Questions[0]) },
		"index not 0":         func(d *Document) { d.Questions[0].Index = 1 },
		"a header":            func(d *Document) { d.Questions[0].Header = "Ask" },
		"multiSelect":         func(d *Document) { d.Questions[0].MultiSelect = true },
		"no title":            func(d *Document) { d.Questions[0].Text = "" },
		"long title":          func(d *Document) { d.Questions[0].Text = strings.Repeat("x", MaxTextRunes+1) },
		"long detail":         func(d *Document) { d.Questions[0].Detail = strings.Repeat("x", MaxTextRunes+1) },
		"one option":          func(d *Document) { d.Questions[0].Options = d.Questions[0].Options[:1] },
		"nine options":        func(d *Document) { d.Questions[0].Options = make([]Option, MaxPromptOptions+1) },
		"empty label":         func(d *Document) { d.Questions[0].Options[1].Label = "" },
		"long label":          func(d *Document) { d.Questions[0].Options[1].Label = strings.Repeat("x", MaxLabelRunes+1) },
		"option description":  func(d *Document) { d.Questions[0].Options[1].Description = "x" },
		"kind question":       func(d *Document) { d.Kind = KindQuestion },
		"kind question, time": func(d *Document) { d.Kind = KindQuestion; d.AskedAt = "2026-12-28T20:11:30.704Z" }, // detail is a prompt's field
	} {
		d := good()
		mutate(&d)
		if d.Valid() {
			t.Errorf("%s: accepted", name)
		}
	}
}
