package startclaudeshell_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests run the real hook script with python3 against a temporary home
// directory. Every payload is synthetic: the shape mirrors a
// Claude Code 2.1.358 PreToolUse payload, the content is invented.

const questionHookSession = "11111111-2222-3333-4444-555555555555"

type hookObj = map[string]any

func questionHookPayload(event, tool string, questions ...any) hookObj {
	payload := hookObj{"hook_event_name": event, "session_id": questionHookSession, "cwd": "/home/kyber/work",
		"transcript_path": "/home/kyber/.claude/projects/-home-kyber-work/" + questionHookSession + ".jsonl", "prompt_id": "p1", "permission_mode": "default"}
	if tool != "" {
		payload["tool_name"] = tool
		payload["tool_use_id"] = "toolu_01SyntheticAsk"
		payload["tool_input"] = hookObj{"questions": questions}
	}
	return payload
}

func syntheticQuestion() hookObj {
	return hookObj{"question": "Which synthetic colour?", "header": "Colour", "multiSelect": false,
		"options": []any{hookObj{"label": "Teal", "description": "Pick teal"}, hookObj{"label": "Plum", "description": "Pick plum"}}}
}

// runQuestionHook runs the hook with stdin and fails unless it exits 0 and
// writes nothing to stdout or stderr. The hook always uses $HOME/.claude:
// CLAUDE_CONFIG_DIR names a directory it must leave alone.
func runQuestionHook(t *testing.T, config, mode string, stdin []byte) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("the pending-question hook test requires python3")
	}
	args := []string{"-I", "-B", "pending-question-hook.py"}
	if mode != "" {
		args = append(args, mode)
	}
	cmd := exec.Command("python3", args...)
	elsewhere := filepath.Join(filepath.Dir(config), "elsewhere")
	cmd.Env = []string{"HOME=" + filepath.Dir(config), "CLAUDE_CONFIG_DIR=" + elsewhere, "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("hook exited with %v", err)
	}
	if _, err := os.Lstat(elsewhere); !os.IsNotExist(err) {
		t.Fatalf("the hook used CLAUDE_CONFIG_DIR (err=%v)", err)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("hook wrote stdout=%q stderr=%q; it must be silent", stdout.String(), stderr.String())
	}
}

func hookJSON(t *testing.T, payload any) []byte {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// newQuestionConfig returns a new $HOME/.claude and the file the hook keeps
// questionHookPayload's call in: <session id>/<tool use id>.json.
func newQuestionConfig(t *testing.T) (config, file string) {
	t.Helper()
	config = filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(config, 0o755); err != nil {
		t.Fatal(err)
	}
	return config, filepath.Join(config, "kyber-pending-question", questionHookSession, "toolu_01SyntheticAsk.json")
}

// plantQuestionFile writes a file the hook did not write, creating its
// directories.
func plantQuestionFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"synthetic":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	got := []string{}
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%s holds %v, want %v", dir, got, want)
	}
}

type questionFile struct {
	ToolUseID string `json:"toolUseId"`
	SessionID string `json:"sessionId"`
	AskedAtMs int64  `json:"askedAtMs"`
	Questions []struct {
		Question string `json:"question"`
		Header   string `json:"header"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
		MultiSelect bool `json:"multiSelect"`
	} `json:"questions"`
}

func readQuestionFile(t *testing.T, path string) questionFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc questionFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decoding %s: %v", data, err)
	}
	return doc
}

// wantNoQuestionFile: the session keeps no question (its directory is empty
// or gone).
func wantNoQuestionFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("question file exists (err=%v)", err)
	}
	wantEntries(t, filepath.Dir(path))
}

func TestPendingQuestionHookWritesAndRemoves(t *testing.T) {
	config, file := newQuestionConfig(t)
	before := time.Now().UnixMilli()
	runQuestionHook(t, config, "pre", hookJSON(t, questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())))

	doc := readQuestionFile(t, file)
	if doc.ToolUseID != "toolu_01SyntheticAsk" || doc.SessionID != questionHookSession || doc.AskedAtMs < before || doc.AskedAtMs > time.Now().UnixMilli() {
		t.Fatalf("file = %+v", doc)
	}
	if len(doc.Questions) != 1 || doc.Questions[0].Question != "Which synthetic colour?" || doc.Questions[0].Header != "Colour" ||
		len(doc.Questions[0].Options) != 2 || doc.Questions[0].Options[1].Label != "Plum" || doc.Questions[0].Options[1].Description != "Pick plum" {
		t.Fatalf("questions = %+v", doc.Questions)
	}
	for path, want := range map[string]os.FileMode{file: 0o600, filepath.Dir(file): 0o700, filepath.Dir(filepath.Dir(file)): 0o700} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), want)
		}
	}
	wantEntries(t, filepath.Dir(file), "toolu_01SyntheticAsk.json") // no temporary file left

	// A second call of the same response is a second file: the first is the
	// question on screen until it is answered.
	second := questionHookPayload("PreToolUse", "AskUserQuestion", hookObj{"question": "Second synthetic?"})
	second["tool_use_id"] = "toolu_02SyntheticAsk"
	runQuestionHook(t, config, "pre", hookJSON(t, second))
	secondFile := filepath.Join(filepath.Dir(file), "toolu_02SyntheticAsk.json")
	if doc := readQuestionFile(t, secondFile); doc.ToolUseID != "toolu_02SyntheticAsk" || doc.Questions[0].Question != "Second synthetic?" || doc.Questions[0].Options == nil {
		t.Fatalf("file = %+v", doc)
	}
	if doc := readQuestionFile(t, file); doc.ToolUseID != "toolu_01SyntheticAsk" {
		t.Fatalf("the first call's file was overwritten: %+v", doc)
	}

	// Answering the first removes only the first.
	runQuestionHook(t, config, "post", hookJSON(t, questionHookPayload("PostToolUse", "AskUserQuestion", syntheticQuestion())))
	wantEntries(t, filepath.Dir(file), "toolu_02SyntheticAsk.json")
	// Removing what is not there is not an error.
	runQuestionHook(t, config, "post", hookJSON(t, questionHookPayload("PostToolUse", "AskUserQuestion", syntheticQuestion())))
	wantEntries(t, filepath.Dir(file), "toolu_02SyntheticAsk.json")
	second["hook_event_name"] = "PostToolUse"
	runQuestionHook(t, config, "post", hookJSON(t, second))
	wantNoQuestionFile(t, secondFile)

	// A PostToolUse that does not say which call was answered keeps none.
	runQuestionHook(t, config, "pre", hookJSON(t, questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())))
	unnamed := questionHookPayload("PostToolUse", "AskUserQuestion", syntheticQuestion())
	delete(unnamed, "tool_use_id")
	runQuestionHook(t, config, "post", hookJSON(t, unnamed))
	wantNoQuestionFile(t, file)
}

// PostToolUse does not run when the operator dismisses the question, so the
// next prompt and the end of the turn remove the session's directory: every
// call's file and any temporary file a killed hook left. Another session's
// questions stay.
func TestPendingQuestionHookPromptAndStopRemove(t *testing.T) {
	const otherSession = "99999999-2222-3333-4444-555555555555"
	for mode, event := range map[string]string{"prompt": "UserPromptSubmit", "stop": "Stop"} {
		t.Run(mode, func(t *testing.T) {
			config, file := newQuestionConfig(t)
			directory := filepath.Dir(filepath.Dir(file))
			runQuestionHook(t, config, "pre", hookJSON(t, questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())))
			second := questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())
			second["tool_use_id"] = "toolu_02SyntheticAsk"
			runQuestionHook(t, config, "pre", hookJSON(t, second))
			plantQuestionFile(t, filepath.Join(filepath.Dir(file), ".question-leftover"))
			plantQuestionFile(t, filepath.Join(directory, ".question-leftover"))
			plantQuestionFile(t, filepath.Join(directory, otherSession, "toolu_other.json"))
			wantEntries(t, filepath.Dir(file), ".question-leftover", "toolu_01SyntheticAsk.json", "toolu_02SyntheticAsk.json")

			payload := questionHookPayload(event, "")
			payload["prompt"] = "synthetic prompt"
			runQuestionHook(t, config, mode, hookJSON(t, payload))
			wantEntries(t, directory, otherSession)
			wantEntries(t, filepath.Join(directory, otherSession), "toolu_other.json")
		})
	}
}

// A payload the hook cannot use (over the size ceiling, not JSON, no usable
// session id) cannot say whose question it is about. A stale question is
// worse than a dropped one: every session's questions are removed, in every
// mode, and nothing is written.
func TestPendingQuestionHookUnusablePayloadRemovesEverything(t *testing.T) {
	oversize := func(event, tool string) []byte {
		payload := questionHookPayload(event, tool, syntheticQuestion())
		payload["padding"] = strings.Repeat("x", 5<<20)
		return hookJSON(t, payload)
	}
	noSession := func(event, tool string) []byte {
		payload := questionHookPayload(event, tool, syntheticQuestion())
		payload["session_id"] = "../escape"
		return hookJSON(t, payload)
	}
	for _, mode := range []struct{ mode, event, tool string }{
		{"pre", "PreToolUse", "AskUserQuestion"},
		{"post", "PostToolUse", "AskUserQuestion"},
		{"prompt", "UserPromptSubmit", ""},
		{"stop", "Stop", ""},
	} {
		for name, stdin := range map[string][]byte{
			"a payload over the size ceiling": oversize(mode.event, mode.tool),
			"not JSON":                        []byte("synthetic garbage {"),
			"empty stdin":                     nil,
			"a JSON list":                     []byte(`[1,2]`),
			"no usable session id":            noSession(mode.event, mode.tool),
		} {
			t.Run(mode.mode+"/"+name, func(t *testing.T) {
				config, file := newQuestionConfig(t)
				directory := filepath.Dir(filepath.Dir(file))
				outside := filepath.Join(t.TempDir(), "kept.json")
				plantQuestionFile(t, outside)
				plantQuestionFile(t, file)
				plantQuestionFile(t, filepath.Join(directory, "99999999-2222-3333-4444-555555555555", "toolu_other.json"))
				plantQuestionFile(t, filepath.Join(directory, ".question-leftover"))
				if err := os.Symlink(filepath.Dir(outside), filepath.Join(directory, "linked-session")); err != nil {
					t.Fatal(err)
				}
				runQuestionHook(t, config, mode.mode, stdin)
				wantEntries(t, directory)
				if _, err := os.Lstat(outside); err != nil {
					t.Fatalf("the hook removed through a symlink: %v", err)
				}
			})
		}
	}
}

func TestPendingQuestionHookIgnoresWhatItDoesNotKnow(t *testing.T) {
	ask := questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())
	with := func(key string, value any) hookObj {
		out := hookObj{}
		for k, v := range ask {
			out[k] = v
		}
		if value == nil {
			delete(out, key)
		} else {
			out[key] = value
		}
		return out
	}
	for _, tc := range []struct {
		name, mode string
		stdin      []byte
	}{
		{"another tool", "pre", hookJSON(t, questionHookPayload("PreToolUse", "Bash", syntheticQuestion()))},
		{"the event does not match the registration", "pre", hookJSON(t, questionHookPayload("PostToolUse", "AskUserQuestion", syntheticQuestion()))},
		{"no mode", "", hookJSON(t, ask)},
		{"an unknown mode", "answer", hookJSON(t, ask)},
		{"not JSON", "pre", []byte("synthetic garbage {")},
		{"empty stdin", "pre", nil},
		{"a JSON list", "pre", []byte(`[1,2]`)},
		{"a payload over the size ceiling", "pre", append(bytes.TrimSuffix(hookJSON(t, with("padding", "x")), []byte(`"x"}`)), []byte(`"`+strings.Repeat("x", 5<<20)+`"}`)...)},
		{"no session id", "pre", hookJSON(t, with("session_id", nil))},
		{"a session id that is not a string", "pre", hookJSON(t, with("session_id", 7))},
		{"a path-like session id", "pre", hookJSON(t, with("session_id", "../../escape"))},
		{"a session id with a slash", "pre", hookJSON(t, with("session_id", "a/b"))},
		{"a dotted session id", "pre", hookJSON(t, with("session_id", "a.b"))},
		{"an over-long session id", "pre", hookJSON(t, with("session_id", strings.Repeat("a", 65)))},
		{"an empty session id", "pre", hookJSON(t, with("session_id", ""))},
		{"no tool use id", "pre", hookJSON(t, with("tool_use_id", nil))},
		{"a path-like tool use id", "pre", hookJSON(t, with("tool_use_id", "toolu/../x"))},
		{"tool input is not an object", "pre", hookJSON(t, with("tool_input", "synthetic"))},
		{"no questions", "pre", hookJSON(t, with("tool_input", hookObj{"questions": []any{}}))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, file := newQuestionConfig(t)
			runQuestionHook(t, config, tc.mode, tc.stdin)
			if _, err := os.Lstat(file); !os.IsNotExist(err) {
				t.Fatalf("a question file was written (err=%v)", err)
			}
			escaped, _ := filepath.Glob(filepath.Join(filepath.Dir(config), "*.json"))
			if len(escaped) != 0 {
				t.Fatalf("written outside the question directory: %v", escaped)
			}
		})
	}
}

func TestPendingQuestionHookBounds(t *testing.T) {
	many := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = hookObj{"label": "Option", "description": "synthetic"}
		}
		return out
	}
	long := func(n int) string { return strings.Repeat("é", n) }

	t.Run("the largest accepted call, with over-long strings cut", func(t *testing.T) {
		config, file := newQuestionConfig(t)
		q := hookObj{"question": "  \u202e" + long(2500), "header": long(105), "multiSelect": true,
			"options": append(many(11), hookObj{"label": long(201), "description": long(501)})}
		runQuestionHook(t, config, "pre", hookJSON(t, questionHookPayload("PreToolUse", "AskUserQuestion", q, q, q, q)))
		doc := readQuestionFile(t, file)
		if len(doc.Questions) != 4 {
			t.Fatalf("questions = %d", len(doc.Questions))
		}
		got := doc.Questions[3]
		if got.Question != long(2000) || got.Header != long(100) || !got.MultiSelect || len(got.Options) != 12 || got.Options[11].Label != long(200) || got.Options[11].Description != long(500) {
			t.Fatalf("strings were not cut to the reader's limits")
		}
	})

	for name, questions := range map[string][]any{
		"too many questions":       {syntheticQuestion(), syntheticQuestion(), syntheticQuestion(), syntheticQuestion(), syntheticQuestion()},
		"too many options":         {hookObj{"question": "Synthetic?", "options": many(13)}},
		"a question with no text":  {hookObj{"header": "Colour"}},
		"a blank question":         {hookObj{"question": " \u202e "}},
		"a question not an object": {"Synthetic?"},
		"an option with no label":  {hookObj{"question": "Synthetic?", "options": []any{hookObj{"description": "x"}}}},
		"a header not a string":    {hookObj{"question": "Synthetic?", "header": 3}},
		"multiSelect not boolean":  {hookObj{"question": "Synthetic?", "multiSelect": "yes"}},
	} {
		t.Run(name, func(t *testing.T) {
			config, file := newQuestionConfig(t)
			// An earlier question of the session is on disk.
			runQuestionHook(t, config, "pre", hookJSON(t, questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())))
			refused := questionHookPayload("PreToolUse", "AskUserQuestion", questions...)
			refused["tool_use_id"] = "toolu_02SyntheticAsk"
			runQuestionHook(t, config, "pre", hookJSON(t, refused))
			// Not kept in part, and the earlier one is not left to stand in
			// for it: nothing of the session is left behind.
			wantEntries(t, filepath.Dir(filepath.Dir(file)))
		})
	}
}

func TestPendingQuestionHookRefusesALinkedDirectory(t *testing.T) {
	for name, link := range map[string]func(file string) string{
		"the question directory": func(file string) string { return filepath.Dir(filepath.Dir(file)) },
		"the session directory":  func(file string) string { return filepath.Dir(file) },
	} {
		t.Run(name, func(t *testing.T) {
			config, file := newQuestionConfig(t)
			elsewhere := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(link(file)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, link(file)); err != nil {
				t.Fatal(err)
			}
			runQuestionHook(t, config, "pre", hookJSON(t, questionHookPayload("PreToolUse", "AskUserQuestion", syntheticQuestion())))
			if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
				t.Fatalf("the hook wrote through a symlink: %v", entries)
			}
		})
	}
}

// The hook is installed where start-claude.sh looks for it, and can only
// observe: its source has no way to print or to return a decision.
func TestPendingQuestionHookIsInstalledAndCannotDecide(t *testing.T) {
	dockerfile, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), "COPY --chmod=0755 images/claude-code/pending-question-hook.py /usr/local/bin/kyber-claude-question\n") {
		t.Fatal("the Dockerfile does not install the pending-question hook")
	}
	start, err := os.ReadFile("start-claude.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(start), "_question_helper=/usr/local/bin/kyber-claude-question\n") {
		t.Fatal("start-claude.sh does not look for the installed hook")
	}
	source, err := os.ReadFile("pending-question-hook.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"print(", "sys.stdout", "permissionDecision", "hookSpecificOutput", "updatedInput", "subprocess", "socket", "urllib"} {
		if strings.Contains(string(source), banned) {
			t.Errorf("pending-question-hook.py contains %q", banned)
		}
	}
	info, err := os.Stat("pending-question-hook.py")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Error("pending-question-hook.py is not executable")
	}
	if strings.Count(string(start), `rm -rf "$KYBER_QUESTION_DIR"`) != 3 {
		t.Error("the question directory must be cleared at boot, in the relaunch script and in the watchdog's fallback launch")
	}
}
