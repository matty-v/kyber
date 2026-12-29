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
// is synthetic: the record shapes mirror Claude Code 2.1.358 session files
// and a Codex 0.179.0 rollout, the content is invented.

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

// --- synthetic Claude Code records -------------------------------------------

func prompt(t *testing.T, at string) string {
	return jsonLine(t, obj{"type": "user", "isSidechain": false, "timestamp": at, "promptId": "p1", "message": obj{"role": "user", "content": "synthetic prompt"}})
}

func option(label, description string) obj { return obj{"label": label, "description": description} }

func colourQuestion() obj {
	return obj{"question": "Which synthetic colour?", "header": "Colour", "multiSelect": false,
		"options": []any{option("Teal", "Pick teal"), option("Plum", "Pick plum")}}
}

// thinking is the block Claude Code writes, as its own record, before the
// tool_use block of the same API response.
func thinking(t *testing.T, at, messageID string) string {
	return jsonLine(t, obj{"type": "assistant", "isSidechain": false, "timestamp": at,
		"message": obj{"id": messageID, "role": "assistant", "stop_reason": "tool_use", "content": []any{obj{"type": "thinking", "thinking": "synthetic"}}}})
}

func toolUse(t *testing.T, at, messageID, toolID, name string, input any) string {
	return jsonLine(t, obj{"type": "assistant", "isSidechain": false, "timestamp": at,
		"message": obj{"id": messageID, "role": "assistant", "stop_reason": "tool_use",
			"content": []any{obj{"type": "tool_use", "id": toolID, "name": name, "input": input, "caller": obj{"type": "direct"}}}},
		"wireToolInputs": obj{toolID: input}})
}

func ask(t *testing.T, at, messageID, toolID string, questions ...any) string {
	return toolUse(t, at, messageID, toolID, "AskUserQuestion", obj{"questions": questions})
}

func assistantText(t *testing.T, at, messageID string) string {
	return jsonLine(t, obj{"type": "assistant", "isSidechain": false, "timestamp": at,
		"message": obj{"id": messageID, "role": "assistant", "stop_reason": "end_turn", "content": []any{obj{"type": "text", "text": "synthetic reply"}}}})
}

// toolResult is the user record Claude Code writes when a tool call ends.
// For AskUserQuestion that is an answer (picked or typed) or, with isError,
// the operator dismissing the question.
func toolResult(t *testing.T, at, toolID, content string, isError bool) string {
	block := obj{"type": "tool_result", "content": content, "tool_use_id": toolID}
	rec := obj{"type": "user", "isSidechain": false, "timestamp": at, "promptId": "p1", "message": obj{"role": "user", "content": []any{block}}}
	if isError {
		block["is_error"] = true
		rec["toolUseResult"] = "User rejected tool use"
		rec["toolDenialKind"] = "user-rejected"
	} else {
		rec["toolUseResult"] = obj{"answers": obj{"Which synthetic colour?": "synthetic"}, "annotations": obj{}}
	}
	return jsonLine(t, rec)
}

// noise is the non-conversation record mix Claude Code writes around a turn.
// The api-request-blob deliberately carries an unanswered AskUserQuestion
// tool_use in a message, which must never be read as a question.
func noise(t *testing.T, at string) string {
	return jsonLine(t, obj{"type": "attachment", "isSidechain": false, "timestamp": at, "attachment": obj{"type": "synthetic"}}) +
		jsonLine(t, obj{"type": "api-request-blob", "hash": "h", "message": obj{"id": "msg_blob", "role": "assistant", "content": []any{
			obj{"type": "tool_use", "id": "toolu_blob", "name": "AskUserQuestion", "input": obj{"questions": []any{colourQuestion()}}}}}}) +
		jsonLine(t, obj{"type": "api-request-route"}) +
		jsonLine(t, obj{"type": "cost-state"}) +
		jsonLine(t, obj{"type": "data-flow-records", "records": []any{}}) +
		jsonLine(t, obj{"type": "last-prompt", "lastPrompt": "synthetic prompt mentioning \"user\" and \"assistant\""}) +
		jsonLine(t, obj{"type": "system", "isSidechain": false, "subtype": "turn_duration", "timestamp": at})
}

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

func (tr *tree) claude(lines ...string) Document {
	tr.t.Helper()
	mustWrite(tr.t, tr.sessionPath(), strings.Join(lines, ""), time.Now())
	return read(tr.t, tr, "claude-code", base)
}

func wantNotPending(t *testing.T, doc Document) {
	t.Helper()
	if !reflect.DeepEqual(doc, Document{}) {
		t.Fatalf("document = %+v, want nothing pending", doc)
	}
}

// --- Claude Code -------------------------------------------------------------

func TestClaudePendingQuestion(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	doc := tr.claude(
		prompt(t, ts(time.Minute)),
		thinking(t, ts(2*time.Minute), "msg_1"),
		ask(t, ts(2*time.Minute+400*time.Millisecond), "msg_1", "toolu_01SyntheticAsk", colourQuestion()),
		noise(t, ts(2*time.Minute+time.Second)),
	)
	want := Document{Pending: true, ID: "toolu_01SyntheticAsk", Kind: "question", AskedAt: ts(2*time.Minute + 400*time.Millisecond),
		Questions: []Question{{Text: "Which synthetic colour?", Header: "Colour",
			Options: []Option{{Label: "Teal", Description: "Pick teal"}, {Label: "Plum", Description: "Pick plum"}}}}}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("document = %+v\nwant       %+v", doc, want)
	}
}

func TestClaudeAnsweredOrDismissedIsNotPending(t *testing.T) {
	requirePython(t)
	for _, tc := range []struct {
		name    string
		content string
		isError bool
	}{
		{"answered by picking an option", `Your questions have been answered: "Which synthetic colour?"="Teal". You can now continue with these answers in mind.`, false},
		{"answered with free text", `The user answered: "Which synthetic colour?"="Synthetic amber". Read the answers carefully.`, false},
		{"cancelled", "The user doesn't want to proceed with this tool use. The tool use was rejected.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			lines := []string{
				prompt(t, ts(time.Minute)),
				thinking(t, ts(2*time.Minute), "msg_1"),
				ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()),
				toolResult(t, ts(3*time.Minute), "toolu_ask", tc.content, tc.isError),
			}
			// Right after the answer, before the model has replied.
			wantNotPending(t, tr.claude(lines...))
			// And once the turn has gone on.
			lines = append(lines, noise(t, ts(3*time.Minute)), assistantText(t, ts(4*time.Minute), "msg_2"), noise(t, ts(4*time.Minute)))
			wantNotPending(t, tr.claude(lines...))
		})
	}
}

func TestClaudeSeveralQuestionsAndMultiSelect(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	second := obj{"question": "Which synthetic toppings?", "header": "Toppings", "multiSelect": true,
		"options": []any{option("Basil", "Add basil"), option("Olives", "Add olives"), obj{"label": "Capers"}}}
	doc := tr.claude(prompt(t, ts(time.Minute)), ask(t, ts(2*time.Minute), "msg_1", "toolu_two", colourQuestion(), second))
	if !doc.Pending || len(doc.Questions) != 2 {
		t.Fatalf("document = %+v", doc)
	}
	if q := doc.Questions[0]; q.Text != "Which synthetic colour?" || q.MultiSelect || len(q.Options) != 2 {
		t.Fatalf("first question = %+v", q)
	}
	want := Question{Text: "Which synthetic toppings?", Header: "Toppings", MultiSelect: true,
		Options: []Option{{Label: "Basil", Description: "Add basil"}, {Label: "Olives", Description: "Add olives"}, {Label: "Capers"}}}
	if !reflect.DeepEqual(doc.Questions[1], want) {
		t.Fatalf("second question = %+v\nwant              %+v", doc.Questions[1], want)
	}
}

func TestClaudeConversationMovedOn(t *testing.T) {
	requirePython(t)
	open := func(t *testing.T) []string {
		return []string{prompt(t, ts(time.Minute)), thinking(t, ts(2*time.Minute), "msg_1"), ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion())}
	}
	for _, tc := range []struct {
		name    string
		after   func(t *testing.T) []string
		pending bool
	}{
		{"a later operator prompt", func(t *testing.T) []string { return []string{prompt(t, ts(5*time.Minute))} }, false},
		{"a later meta line", func(t *testing.T) []string {
			return []string{jsonLine(t, obj{"type": "user", "isSidechain": false, "isMeta": true, "timestamp": ts(5 * time.Minute), "message": obj{"role": "user", "content": []any{obj{"type": "text", "text": "synthetic caveat"}}}})}
		}, false},
		{"a later assistant record from another response", func(t *testing.T) []string { return []string{assistantText(t, ts(5*time.Minute), "msg_2")} }, false},
		{"a later assistant record with no message id", func(t *testing.T) []string {
			return []string{jsonLine(t, obj{"type": "assistant", "isSidechain": false, "timestamp": ts(5 * time.Minute), "message": obj{"role": "assistant", "content": []any{obj{"type": "text", "text": "synthetic"}}}})}
		}, false},
		{"a later tool result with no id", func(t *testing.T) []string {
			return []string{jsonLine(t, obj{"type": "user", "isSidechain": false, "timestamp": ts(5 * time.Minute), "message": obj{"role": "user", "content": []any{obj{"type": "tool_result", "content": "synthetic"}}}})}
		}, false},
		{"a later line that is not JSON", func(t *testing.T) []string { return []string{`{"type":"user","message":` + "\n"} }, false},
		// The same response also called another tool, which finished while
		// the question was still on screen: that answers nothing.
		{"a sibling tool call of the same response and its result", func(t *testing.T) []string {
			return []string{
				toolUse(t, ts(2*time.Minute), "msg_1", "toolu_sibling", "Read", obj{"file_path": "/synthetic"}),
				toolResult(t, ts(2*time.Minute+time.Second), "toolu_sibling", "synthetic file", false),
				noise(t, ts(2*time.Minute+time.Second)),
			}
		}, true},
		{"a subagent's records", func(t *testing.T) []string {
			return []string{
				jsonLine(t, obj{"type": "user", "isSidechain": true, "timestamp": ts(3 * time.Minute), "message": obj{"role": "user", "content": "synthetic task"}}),
				jsonLine(t, obj{"type": "assistant", "isSidechain": true, "timestamp": ts(3 * time.Minute), "message": obj{"id": "msg_side", "role": "assistant", "content": []any{obj{"type": "text", "text": "synthetic"}}}}),
			}
		}, true},
		{"a line still being written", func(t *testing.T) []string {
			return []string{`{"type":"user","message":{"role":"user","content":"synthetic half`}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			doc := tr.claude(append(open(t), tc.after(t)...)...)
			if doc.Pending != tc.pending {
				t.Fatalf("pending = %v, want %v (%+v)", doc.Pending, tc.pending, doc)
			}
			if tc.pending && doc.ID != "toolu_ask" {
				t.Fatalf("id = %q", doc.ID)
			}
		})
	}
}

func TestClaudeOnlyTheLastQuestionCounts(t *testing.T) {
	requirePython(t)
	t.Run("an answered question, then a pending one", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		doc := tr.claude(
			prompt(t, ts(time.Minute)),
			ask(t, ts(2*time.Minute), "msg_1", "toolu_first", colourQuestion()),
			toolResult(t, ts(3*time.Minute), "toolu_first", "synthetic answer", false),
			thinking(t, ts(4*time.Minute), "msg_2"),
			ask(t, ts(4*time.Minute), "msg_2", "toolu_second", obj{"question": "Second synthetic question?", "options": []any{option("Yes", "Go on"), option("No", "Stop")}}),
		)
		if !doc.Pending || doc.ID != "toolu_second" || doc.Questions[0].Text != "Second synthetic question?" || doc.Questions[0].Header != "" {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("an unanswered question, then an answered one", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(
			prompt(t, ts(time.Minute)),
			ask(t, ts(2*time.Minute), "msg_1", "toolu_first", colourQuestion()),
			ask(t, ts(4*time.Minute), "msg_2", "toolu_second", colourQuestion()),
			toolResult(t, ts(5*time.Minute), "toolu_second", "synthetic answer", false),
		))
	})
	t.Run("a sidechain question is not the operator's", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		line := ask(t, ts(2*time.Minute), "msg_1", "toolu_side", colourQuestion())
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), strings.Replace(line, `"isSidechain":false`, `"isSidechain":true`, 1)))
	})
	t.Run("a turn with no question", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), toolUse(t, ts(2*time.Minute), "msg_1", "toolu_read", "Read", obj{"file_path": "/synthetic"})))
	})
	t.Run("a question before the last operator prompt is never reached", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(ask(t, ts(time.Minute), "msg_1", "toolu_old", colourQuestion()), prompt(t, ts(2*time.Minute)), noise(t, ts(2*time.Minute))))
	})
}

// One assistant response can make several AskUserQuestion calls. Claude Code
// (2.1.358) writes each as its own record with the same message id and shows
// them in order, so the earliest unanswered one is what is on screen.
func TestClaudeSeveralAsksInOneResponse(t *testing.T) {
	requirePython(t)
	second := obj{"question": "Second synthetic question?", "options": []any{option("Yes", "Go on"), option("No", "Stop")}}
	open := func(t *testing.T) []string {
		return []string{
			prompt(t, ts(time.Minute)),
			thinking(t, ts(2*time.Minute), "msg_1"),
			ask(t, ts(2*time.Minute+100*time.Millisecond), "msg_1", "toolu_first", colourQuestion()),
			ask(t, ts(2*time.Minute+200*time.Millisecond), "msg_1", "toolu_second", second),
		}
	}
	t.Run("none answered: the first", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		doc := tr.claude(append(open(t), noise(t, ts(2*time.Minute+time.Second)))...)
		if !doc.Pending || doc.ID != "toolu_first" || doc.AskedAt != ts(2*time.Minute+100*time.Millisecond) || len(doc.Questions) != 1 || doc.Questions[0].Text != "Which synthetic colour?" {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("first answered: the second", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		doc := tr.claude(append(open(t), toolResult(t, ts(3*time.Minute), "toolu_first", "synthetic answer", false))...)
		if !doc.Pending || doc.ID != "toolu_second" || doc.AskedAt != ts(2*time.Minute+200*time.Millisecond) || doc.Questions[0].Text != "Second synthetic question?" {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("first dismissed: the second", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		doc := tr.claude(append(open(t), toolResult(t, ts(3*time.Minute), "toolu_first", "rejected", true))...)
		if !doc.Pending || doc.ID != "toolu_second" {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("both answered", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(append(open(t),
			toolResult(t, ts(3*time.Minute), "toolu_first", "synthetic answer", false),
			toolResult(t, ts(4*time.Minute), "toolu_second", "synthetic answer", false))...))
	})
	t.Run("both calls in one record", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		block := func(id string, q obj) obj {
			return obj{"type": "tool_use", "id": id, "name": "AskUserQuestion", "input": obj{"questions": []any{q}}}
		}
		both := jsonLine(t, obj{"type": "assistant", "isSidechain": false, "timestamp": ts(2 * time.Minute),
			"message": obj{"id": "msg_1", "role": "assistant", "content": []any{block("toolu_first", colourQuestion()), block("toolu_second", second)}}})
		if doc := tr.claude(prompt(t, ts(time.Minute)), both); !doc.Pending || doc.ID != "toolu_first" {
			t.Fatalf("document = %+v", doc)
		}
		if doc := tr.claude(prompt(t, ts(time.Minute)), both, toolResult(t, ts(3*time.Minute), "toolu_first", "synthetic answer", false)); !doc.Pending || doc.ID != "toolu_second" {
			t.Fatalf("after the first answer: document = %+v", doc)
		}
	})
	t.Run("an unanswered question of an earlier response is not reached", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(
			prompt(t, ts(time.Minute)),
			ask(t, ts(2*time.Minute), "msg_0", "toolu_old", colourQuestion()),
			ask(t, ts(3*time.Minute), "msg_1", "toolu_new", second),
			toolResult(t, ts(4*time.Minute), "toolu_new", "synthetic answer", false),
		))
	})
	t.Run("the first call is malformed: the second is not shown in its place", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(
			prompt(t, ts(time.Minute)),
			toolUse(t, ts(2*time.Minute), "msg_1", "toolu_first", "AskUserQuestion", obj{"questions": "synthetic"}),
			ask(t, ts(2*time.Minute), "msg_1", "toolu_second", second),
		))
	})
	t.Run("an unreadable record inside the response that asked", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		// It could be an earlier, unanswered question of the same response.
		wantNotPending(t, tr.claude(
			prompt(t, ts(time.Minute)),
			thinking(t, ts(2*time.Minute), "msg_1"),
			`{"type":"assistant","message":`+"\n",
			ask(t, ts(2*time.Minute), "msg_1", "toolu_second", second),
		))
	})
}

// Text the operator will read must not carry characters that hide or
// reorder what is displayed.
func TestClaudeUnsafeCharactersAreRemoved(t *testing.T) {
	requirePython(t)
	tr := newTree(t, ".claude/projects")
	// C0 (NUL, ESC, CR), DEL, C1 (U+0085, U+009B), bidi overrides and
	// isolates. Newline and tab stay.
	dirty := func(s string) string {
		return "\x00\x1b[31m" + s + "\r\x7f\u0085\u009b\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069 end"
	}
	q := obj{"question": dirty("Line one\n\ttabbed"), "header": dirty("Head"), "options": []any{option(dirty("Label"), dirty("Describe"))}}
	line := ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", q)
	// A lone surrogate cannot be written by encoding/json; put the escape in.
	line = strings.Replace(line, "Line one", `Line \ud800one\udfff`, 1)
	doc := tr.claude(prompt(t, ts(time.Minute)), line)
	want := []Question{{Text: "[31mLine one\n\ttabbed end", Header: "[31mHead end", Options: []Option{{Label: "[31mLabel end", Description: "[31mDescribe end"}}}}
	if !doc.Pending || !reflect.DeepEqual(doc.Questions, want) {
		t.Fatalf("questions = %#v\nwant        %#v", doc.Questions, want)
	}

	t.Run("the limit applies after removal", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		text := strings.Repeat("\u202e", 50) + strings.Repeat("é", MaxHeaderRunes)
		doc := tr.claude(prompt(t, ts(time.Minute)), ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", obj{"question": "Synthetic?", "header": text}))
		if !doc.Pending || doc.Questions[0].Header != strings.Repeat("é", MaxHeaderRunes) {
			t.Fatalf("header = %q", doc.Questions[0].Header)
		}
	})
	t.Run("a string of nothing else is blank", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", obj{"question": "\u202e\x00\u2066"})))
	})
}

func TestClaudeMalformedAndOversizedInput(t *testing.T) {
	requirePython(t)
	many := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = option(fmt.Sprintf("Option %d", i), "synthetic")
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		input any
		id    string
	}{
		{"input is not an object", "synthetic", "toolu_ask"},
		{"questions missing", obj{}, "toolu_ask"},
		{"questions empty", obj{"questions": []any{}}, "toolu_ask"},
		{"questions not a list", obj{"questions": obj{"question": "Synthetic?"}}, "toolu_ask"},
		{"a question is not an object", obj{"questions": []any{"Synthetic?"}}, "toolu_ask"},
		{"question text missing", obj{"questions": []any{obj{"header": "Colour", "options": []any{option("Teal", "x")}}}}, "toolu_ask"},
		{"question text blank", obj{"questions": []any{obj{"question": "   ", "options": []any{}}}}, "toolu_ask"},
		{"question text not a string", obj{"questions": []any{obj{"question": 7}}}, "toolu_ask"},
		{"header not a string", obj{"questions": []any{obj{"question": "Synthetic?", "header": []any{"x"}}}}, "toolu_ask"},
		{"options not a list", obj{"questions": []any{obj{"question": "Synthetic?", "options": "Teal"}}}, "toolu_ask"},
		{"an option is not an object", obj{"questions": []any{obj{"question": "Synthetic?", "options": []any{"Teal"}}}}, "toolu_ask"},
		{"an option has no label", obj{"questions": []any{obj{"question": "Synthetic?", "options": []any{obj{"description": "x"}}}}}, "toolu_ask"},
		{"an option description is not a string", obj{"questions": []any{obj{"question": "Synthetic?", "options": []any{obj{"label": "Teal", "description": 3}}}}}, "toolu_ask"},
		{"multiSelect not a boolean", obj{"questions": []any{obj{"question": "Synthetic?", "multiSelect": "yes"}}}, "toolu_ask"},
		{"too many questions", obj{"questions": []any{colourQuestion(), colourQuestion(), colourQuestion(), colourQuestion(), colourQuestion()}}, "toolu_ask"},
		{"too many options", obj{"questions": []any{obj{"question": "Synthetic?", "options": many(MaxOptions + 1)}}}, "toolu_ask"},
		{"an id with unexpected characters", obj{"questions": []any{colourQuestion()}}, "toolu/../ask"},
		{"an empty id", obj{"questions": []any{colourQuestion()}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), toolUse(t, ts(2*time.Minute), "msg_1", tc.id, "AskUserQuestion", tc.input)))
		})
	}

	t.Run("an id that is not a string", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		line := strings.Replace(ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()), `"id":"toolu_ask"`, `"id":["toolu_ask"]`, 1)
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), line))
	})

	t.Run("the largest accepted call, with over-long strings cut", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		long := func(n int) string { return strings.Repeat("é", n) }
		q := obj{"question": "  " + long(MaxTextRunes+500), "header": long(MaxHeaderRunes + 5), "multiSelect": true,
			"options": append(many(MaxOptions-1), option(long(MaxLabelRunes+1), long(MaxDescriptionRunes+1)))}
		doc := tr.claude(prompt(t, ts(time.Minute)), ask(t, ts(2*time.Minute), "msg_1", "toolu_big", q, q, q, q))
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

	t.Run("a record too long to read after the question", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		// One 9 MiB line: over the reader's per-line ceiling, so its content
		// is unknown. It could be the answer.
		huge := `{"type":"attachment","attachment":"` + strings.Repeat("x", 9<<20) + `"}` + "\n"
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()), huge))
	})

	t.Run("the question lies beyond the bounded scan", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		filler := strings.Repeat(jsonLine(t, obj{"type": "attachment", "attachment": strings.Repeat("y", 1<<20)}), 17)
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()), filler))
	})
}

func TestClaudeHarnessStart(t *testing.T) {
	requirePython(t)
	write := func(t *testing.T) *tree {
		tr := newTree(t, ".claude/projects")
		mustWrite(t, tr.sessionPath(), prompt(t, ts(time.Minute))+ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()), time.Now())
		return tr
	}
	t.Run("asked by the running harness", func(t *testing.T) {
		if doc := read(t, write(t), "claude-code", base.Add(time.Minute)); !doc.Pending {
			t.Fatal("a question asked after the harness started is not reported")
		}
	})
	t.Run("asked before the container started", func(t *testing.T) {
		wantNotPending(t, read(t, write(t), "claude-code", base.Add(10*time.Minute)))
	})
	t.Run("harness start unknown", func(t *testing.T) {
		wantNotPending(t, read(t, write(t), "claude-code", time.Time{}))
	})
	t.Run("asked before an in-container relaunch", func(t *testing.T) {
		tr := write(t)
		registry := filepath.Join(filepath.Dir(tr.root), "sessions", "4242.json")
		mustWrite(t, registry, jsonLine(t, obj{"kind": "interactive", "entrypoint": "cli", "tmux": obj{}, "startedAt": base.Add(10 * time.Minute).UnixMilli()}), time.Now())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("a record with no usable timestamp", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		line := strings.Replace(ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()), `"timestamp":"`+ts(2*time.Minute)+`"`, `"timestamp":"yesterday"`, 1)
		wantNotPending(t, tr.claude(prompt(t, ts(time.Minute)), line))
	})
}

func TestClaudeSessionSelectionAndLinks(t *testing.T) {
	requirePython(t)
	pending := func(t *testing.T) string {
		return prompt(t, ts(time.Minute)) + ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion())
	}
	t.Run("no projects root", func(t *testing.T) {
		tr := &tree{t: t, home: t.TempDir(), sub: ".claude/projects"}
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("no session", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		mustMkdir(t, filepath.Join(tr.root, "-home-kyber-work"))
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("only the newest session is read", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		mustWrite(t, tr.sessionPath(), pending(t), time.Now().Add(-time.Hour))
		newer := filepath.Join(tr.root, "-home-kyber-work", "99999999-2222-3333-4444-555555555555.jsonl")
		mustWrite(t, newer, prompt(t, ts(30*time.Minute)), time.Now())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("the other persistence layouts", func(t *testing.T) {
		for _, layout := range []string{"overlay/upper/home/kyber", "home"} {
			tr := &tree{t: t, home: t.TempDir(), sub: ".claude/projects"}
			tr.root = filepath.Join(tr.home, layout, tr.sub)
			mustWrite(t, tr.sessionPath(), pending(t), time.Now())
			if doc := read(t, tr, "claude-code", base); !doc.Pending {
				t.Fatalf("layout %s: not found", layout)
			}
		}
	})
	t.Run("a symlinked session file is refused", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		outside := filepath.Join(t.TempDir(), "outside.jsonl")
		mustWrite(t, outside, pending(t), time.Now())
		mustMkdir(t, filepath.Dir(tr.sessionPath()))
		if err := os.Symlink(outside, tr.sessionPath()); err != nil {
			t.Fatal(err)
		}
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("a symlinked project directory is refused", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		outside := filepath.Join(t.TempDir(), "project")
		mustWrite(t, filepath.Join(outside, claudeSession+".jsonl"), pending(t), time.Now())
		if err := os.Symlink(outside, filepath.Join(tr.root, "-home-kyber-work")); err != nil {
			t.Fatal(err)
		}
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("a fifo named like a session does not hang the reader", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		mustMkdir(t, filepath.Dir(tr.sessionPath()))
		if err := exec.Command("mkfifo", tr.sessionPath()).Run(); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
}

// registryEntry writes a Claude Code per-process registry file of the shape a
// Kyber agent's harness leaves: interactive, cli, tmux-hosted.
func (tr *tree) registryEntry(pid int, started time.Time, fields obj) {
	tr.t.Helper()
	doc := obj{"pid": pid, "cwd": "/home/kyber/work", "startedAt": started.UnixMilli(), "procStart": "123", "kind": "interactive", "entrypoint": "cli", "tmux": "agent:@0.%0"}
	for k, v := range fields {
		doc[k] = v
	}
	mustWrite(tr.t, filepath.Join(filepath.Dir(tr.root), "sessions", fmt.Sprintf("%d.json", pid)), jsonLine(tr.t, doc), time.Now())
}

// The harness process names its session in the registry; the question reader
// reads that session, not whichever file was written last.
func TestClaudeSessionFromRegistry(t *testing.T) {
	requirePython(t)
	const otherSession = "99999999-2222-3333-4444-555555555555"
	pending := func(t *testing.T, id string) string {
		return prompt(t, ts(time.Minute)) + ask(t, ts(2*time.Minute), "msg_1", id, colourQuestion())
	}
	other := func(tr *tree, project string) string { return filepath.Join(tr.root, project, otherSession+".jsonl") }

	t.Run("a newer unrelated session file does not hide the live question", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"sessionId": claudeSession})
		mustWrite(t, tr.sessionPath(), pending(t, "toolu_ask"), time.Now().Add(-time.Hour))
		mustWrite(t, other(tr, "-home-kyber-work"), prompt(t, ts(30*time.Minute)), time.Now())
		if doc := read(t, tr, "claude-code", base); !doc.Pending || doc.ID != "toolu_ask" {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("a nested session's question is not the agent's", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"sessionId": claudeSession})
		// The nested harness is headless: its registry entry is not trusted.
		tr.registryEntry(5151, base.Add(time.Minute), obj{"sessionId": otherSession, "entrypoint": "sdk-cli", "tmux": nil})
		mustWrite(t, tr.sessionPath(), prompt(t, ts(time.Minute))+toolUse(t, ts(2*time.Minute), "msg_1", "toolu_bash", "Bash", obj{"command": "synthetic"}), time.Now().Add(-time.Hour))
		mustWrite(t, other(tr, "-tmp-nested"), pending(t, "toolu_nested"), time.Now())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("entries that name different sessions", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"sessionId": claudeSession})
		tr.registryEntry(5151, base.Add(time.Minute), obj{"sessionId": otherSession})
		mustWrite(t, tr.sessionPath(), pending(t, "toolu_ask"), time.Now())
		mustWrite(t, other(tr, "-tmp-nested"), pending(t, "toolu_nested"), time.Now().Add(-time.Hour))
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("entries that agree", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"sessionId": claudeSession})
		tr.registryEntry(5151, base.Add(time.Minute), obj{"sessionId": claudeSession})
		mustWrite(t, tr.sessionPath(), pending(t, "toolu_ask"), time.Now())
		if doc := read(t, tr, "claude-code", base); !doc.Pending {
			t.Fatal("not found")
		}
	})
	t.Run("an entry left by a process from before this container is ignored", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base.Add(-24*time.Hour), obj{"sessionId": otherSession})
		tr.registryEntry(5151, base, obj{"sessionId": claudeSession})
		mustWrite(t, tr.sessionPath(), pending(t, "toolu_ask"), time.Now().Add(-time.Hour))
		mustWrite(t, other(tr, "-home-kyber-work"), pending(t, "toolu_old"), time.Now())
		if doc := read(t, tr, "claude-code", base); !doc.Pending || doc.ID != "toolu_ask" {
			t.Fatalf("document = %+v", doc)
		}
	})
	t.Run("the named session has no file", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"sessionId": claudeSession})
		mustWrite(t, other(tr, "-home-kyber-work"), pending(t, "toolu_other"), time.Now())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("the named session is a symlink", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base, obj{"sessionId": claudeSession})
		outside := filepath.Join(t.TempDir(), "outside.jsonl")
		mustWrite(t, outside, pending(t, "toolu_ask"), time.Now())
		mustMkdir(t, filepath.Dir(tr.sessionPath()))
		if err := os.Symlink(outside, tr.sessionPath()); err != nil {
			t.Fatal(err)
		}
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	t.Run("the question predates the registered process", func(t *testing.T) {
		tr := newTree(t, ".claude/projects")
		tr.registryEntry(4242, base.Add(10*time.Minute), obj{"sessionId": claudeSession})
		mustWrite(t, tr.sessionPath(), pending(t, "toolu_ask"), time.Now())
		wantNotPending(t, read(t, tr, "claude-code", base))
	})
	for _, tc := range []struct {
		name string
		id   any
	}{{"no session id", nil}, {"a session id that is not a string", 7}, {"a session id that is a path", "../../outside"}} {
		t.Run(tc.name+": the newest file is used", func(t *testing.T) {
			tr := newTree(t, ".claude/projects")
			fields := obj{}
			if tc.id != nil {
				fields["sessionId"] = tc.id
			}
			tr.registryEntry(4242, base, fields)
			mustWrite(t, tr.sessionPath(), pending(t, "toolu_ask"), time.Now())
			if doc := read(t, tr, "claude-code", base); !doc.Pending {
				t.Fatal("not found")
			}
		})
	}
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
	mustWrite(t, tr.sessionPath(), prompt(t, ts(time.Minute))+ask(t, ts(2*time.Minute), "msg_1", "toolu_ask", colourQuestion()), time.Now())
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
	for _, shared := range []string{"def open_regular(", "def lines_backwards(", "def active_session(", "O_NOFOLLOW", "TRANSCRIPT_ROOTFS_ROOT"} {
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
	// Codex has a reader but is not served until it is verified on a real agent.
	for runtimeID, want := range map[string]string{"claude-code": "claude-code", "codex": "", "hermes": "", "": "", "CLAUDE-CODE": ""} {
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
	for name, mutate := range map[string]func(*Document){
		"not pending with a question": func(d *Document) { d.Pending = false },
		"no id":                       func(d *Document) { d.ID = "" },
		"path-like id":                func(d *Document) { d.ID = "../x" },
		"reserved kind":               func(d *Document) { d.Kind = "other" },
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
