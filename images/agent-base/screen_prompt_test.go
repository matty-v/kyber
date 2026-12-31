package agent_base_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// These tests run kyber-screen-prompt against the stub tmux of
// answer_question_test.go, which replays pane captures. One prompt is a real
// capture and one is transcribed from a screenshot
// (screen_prompt_captures_test.go); every other screen that is not a capture
// from the answer or session-input tests is marked built. Nothing here proves
// a real TUI takes the keys: that is the acceptance run on a real agent.

// --- built screens ---------------------------------------------------------------

// The folder-trust prompt with the cursor on the second row: the real
// capture with the cursor moved by hand (Down was seen to do this; the
// screen after it was not captured).
var ccBuiltTrustSecond = strings.Replace(ccRealTrust, " ❯ No, exit\n   Yes, I trust this folder", "   No, exit\n ❯ Yes, I trust this folder", 1)

// builtPrompt draws a prompt in the recognised layout from its parts.
func builtPrompt(heading string, rows ...string) string {
	return "────────────────────────────────────────\n" + heading + "\n" + strings.Join(rows, "\n") + "\n\n enter to confirm · esc to cancel\n"
}

// --- harness ---------------------------------------------------------------------

type promptRead struct {
	Pending bool     `json:"pending"`
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Detail  string   `json:"detail"`
	Options []string `json:"options"`
	Cursor  *int     `json:"cursor"`
}

// screenPromptID is the script's id: sha256 over the title, the detail and
// the labels, each without whitespace, joined by NUL; the first 16 hex.
func screenPromptID(parts ...string) string {
	squashed := make([]string, len(parts))
	for n, part := range parts {
		squashed[n] = strings.Join(strings.Fields(part), "")
	}
	sum := sha256.Sum256([]byte(strings.Join(squashed, "\x00")))
	return "screen-" + hex.EncodeToString(sum[:])[:16]
}

var (
	trustID  = screenPromptID("Trust this folder?", "/tmp/newproj\nFiles here can run code without asking. Learn more", "No, exit", "Yes, I trust this folder")
	resumeID = screenPromptID("This session is 1d 22h old and 346.1k tokens.",
		"Resuming the full session uses a lot of your usage limits. Resuming from a summary uses less.",
		"Resume from summary (instant, recommended)", "Resume full session as-is", "Don't ask again")
)

// runPrompt executes kyber-screen-prompt and returns its stdout and stderr.
func (h *inputHarness) runPrompt(mode, runtime, stdin string, extraEnv ...string) (string, string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dispatchRepoRoot(h.t), "images/agent-base/scripts/kyber-screen-prompt"), mode, runtime)
	cmd.Env = append(os.Environ(),
		"PATH="+h.pathEnv,
		"HOME="+h.home,
		"KYBER_JOBS_LOCK_DIR="+h.lockDir,
		"KYBER_JOBS_TMUX_SESSION=agent",
		"KYBER_ANSWER_WAIT_SCALE=0.02",
		"TMUX_STUB_COMMAND=claude",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		h.t.Fatalf("run: %v (stderr %d bytes)", err, stderr.Len())
	}
	return stdout.String(), stderr.String()
}

// readPrompt runs `read` and decodes its one line.
func (h *inputHarness) readPrompt(runtime string, extraEnv ...string) promptRead {
	h.t.Helper()
	out, stderr := h.runPrompt("read", runtime, "", extraEnv...)
	if stderr != "" {
		h.t.Errorf("stderr = %q, want nothing", stderr)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		h.t.Fatalf("stdout is not one line: %q", out)
	}
	var got promptRead
	d := json.NewDecoder(strings.NewReader(out))
	d.DisallowUnknownFields()
	if err := d.Decode(&got); err != nil {
		h.t.Fatalf("stdout is not the document: %v", err)
	}
	// A read changes nothing: no key, no copy-mode cancel, no resize.
	if got := h.sent(); len(got) != 0 {
		h.t.Errorf("read sent %q to the pane", got)
	}
	if got := h.read("size.log"); got != "" {
		h.t.Errorf("read resized the window: %q", got)
	}
	return got
}

func (h *inputHarness) wantNotPending(runtime string, extraEnv ...string) {
	h.t.Helper()
	if out, _ := h.runPrompt("read", runtime, "", extraEnv...); out != "{\"pending\": false}\n" {
		h.t.Errorf("stdout = %q, want nothing pending", out)
	}
	if got := h.sent(); len(got) != 0 {
		h.t.Errorf("read sent %q to the pane", got)
	}
}

func choice(id string, option int) string {
	return fmt.Sprintf(`{"id":%q,"option":%d}`, id, option)
}

// --- read ------------------------------------------------------------------------

func TestScreenPromptRead_RealTrustPrompt(t *testing.T) {
	h := setupInputHarness(t, ccRealTrust)
	got := h.readPrompt("claude-code", "TMUX_STUB_WIDTH=100")
	zero := 0
	want := promptRead{Pending: true, ID: trustID, Title: "Trust this folder?",
		Detail:  "/tmp/newproj\nFiles here can run code without asking. Learn more",
		Options: []string{"No, exit", "Yes, I trust this folder"}, Cursor: &zero}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read = %+v, want %+v", got, want)
	}
	// The capture reaches into the scrollback, and nothing else was asked of tmux.
	if argv := h.read("argv.log"); !strings.Contains(argv, "capture-pane -p -S -40 -t %7") || strings.Contains(argv, "send-keys") {
		t.Errorf("argv.log = %s", argv)
	}
}

// The same prompt as a 42x13 pane shows it: no blank lines, one line wrapped.
// The title, the detail, the labels and so the id are those of the 100-column
// drawing. That capture was of another folder (/tmp/newproj), so the
// 100-column screen compared here is DERIVED from the real one by replacing
// the path with this capture's (/tmp/newproj2); nothing else differs.
func TestScreenPromptRead_RealTrustPromptInAShortPane(t *testing.T) {
	short := setupInputHarness(t, ccRealTrustShort).readPrompt("claude-code", "TMUX_STUB_WIDTH=42")
	zero := 0
	want := promptRead{Pending: true, ID: screenPromptID("Trust this folder?", "/tmp/newproj2\nFiles here can run code without asking. Learn more", "No, exit", "Yes, I trust this folder"),
		Title:   "Trust this folder?",
		Detail:  "/tmp/newproj2\nFiles here can run code without asking. Learn more",
		Options: []string{"No, exit", "Yes, I trust this folder"}, Cursor: &zero}
	if !reflect.DeepEqual(short, want) {
		t.Errorf("read = %+v, want %+v", short, want)
	}
	if strings.Count(ccRealTrust, "/tmp/newproj") != 1 {
		t.Fatal("the real capture names its folder once")
	}
	wide := setupInputHarness(t, strings.Replace(ccRealTrust, "/tmp/newproj", "/tmp/newproj2", 1)).readPrompt("claude-code", "TMUX_STUB_WIDTH=100")
	if !reflect.DeepEqual(wide, short) {
		t.Errorf("100 columns = %+v, 42x13 = %+v", wide, short)
	}
	// With the width unknown every heading line is its own paragraph; the id
	// (whitespace left out) is the same.
	if unknown := setupInputHarness(t, ccRealTrustShort).readPrompt("claude-code", "TMUX_STUB_WIDTH=0"); unknown.ID != want.ID {
		t.Errorf("width unknown: %+v", unknown)
	}
}

func TestScreenPromptRead_TranscribedResumePrompt(t *testing.T) {
	h := setupInputHarness(t, ccTranscribedResume)
	got := h.readPrompt("claude-code", "TMUX_STUB_WIDTH=44")
	zero := 0
	want := promptRead{Pending: true, ID: resumeID, Title: "This session is 1d 22h old and 346.1k tokens.",
		Detail:  "Resuming the full session uses a lot of your usage limits. Resuming from a summary uses less.",
		Options: []string{"Resume from summary (instant, recommended)", "Resume full session as-is", "Don't ask again"}, Cursor: &zero}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read = %+v, want %+v", got, want)
	}
}

// The id does not move when the harness re-wraps the prompt or the cursor
// moves; the cursor position is reported.
func TestScreenPromptRead_IDIgnoresWrappingAndTheCursor(t *testing.T) {
	narrow := setupInputHarness(t, ccBuiltTrustNarrow).readPrompt("claude-code", "TMUX_STUB_WIDTH=42")
	if narrow.ID != trustID || narrow.Detail != "/tmp/newproj\nFiles here can run code without asking. Learn more" {
		t.Errorf("42 columns: %+v", narrow)
	}
	second := setupInputHarness(t, ccBuiltTrustSecond).readPrompt("claude-code")
	if second.ID != trustID || second.Cursor == nil || *second.Cursor != 1 {
		t.Errorf("cursor on the second row: %+v", second)
	}
	// The conversation over the rule does not matter, a rendered rule and
	// the operator's message in it included: those are not a composer.
	under := setupInputHarness(t, ccBuiltTranscriptAbove+ccRealTrust).readPrompt("claude-code")
	if under.ID != trustID {
		t.Errorf("with a conversation above: %+v", under)
	}
}

// Nothing but the recognised shape is a prompt.
func TestScreenPromptRead_NotAPrompt(t *testing.T) {
	nine := []string{" ❯ 1. One"}
	for n := 2; n <= 9; n++ {
		nine = append(nine, fmt.Sprintf("   %d. Row", n))
	}
	thirteen := strings.Repeat(" line\n", 13)
	for name, screen := range map[string]string{
		// Real captures of other screens.
		"real question dialog":              ccFruit,
		"real question, free row focused":   ccColourFocused,
		"real question, two questions":      ccPet,
		"real question review screen":       ccSubmit,
		"real multiSelect question":         ccToppings,
		"real multiSelect, free row ticked": ccSaucesFreeTicked,
		"real survey":                       ccSurvey,
		"real idle":                         ccRealIdle,
		"real working":                      ccRealWorking,
		"real working, messages queued":     ccRealWorkingQueued,
		"real working, small pane":          ccRealWorkingNarrow,
		"real after an interrupt":           ccRealAfterInterrupt,
		"real codex idle":                   cxRealIdle,
		"real codex answer screen":          cxFruit,
		// Built.
		"blank screen":                          "",
		"built idle":                            ccIdle,
		"narrow question":                       ccNarrow,
		"prompt scrolled up, composer under it": ccRealTrust + ccRealIdle,
		// A composer is still drawn above: what is under it is not a prompt.
		"real composer, then the real prompt":      ccRealIdle + ccRealTrust,
		"a look-alike prompt in the status line":   ccBuiltStatusLineImitation,
		"a look-alike far below the composer":      ccRealIdle + strings.Repeat("  status\n", 45) + builtPrompt(" Title\n", " ❯ Yes", "   No"),
		"a composer holding a queued-message hint": ccRealWorkingQueued + builtPrompt(" Title\n", " ❯ Yes", "   No"),
		// multiSelect's Submit row: its footer ENDS with the prompt's footer.
		"multiSelect on Submit": toppings(0, "1001", "extra olives"),
		"multiSelect on Submit, footer wrapped so its last line is the prompt's footer": "────────────────────────────────────────\n  Ask · Toppings\n\n  ❯ Cheese\n    Ham\n\n  ↑/↓ to navigate ·\n  enter to confirm · esc to cancel\n",
		"the footer quoted in the conversation":                                         "● Then press enter to confirm · esc to cancel\n" + ccRealIdle,
		"the footer with more on its line":                                              builtPrompt(" Title\n", " ❯ Yes", "   No") + " enter to confirm · esc to cancel · tab to amend\n",
		"no cursor row":                                                                 builtPrompt(" Title\n", "   Yes", "   No"),
		"two cursor rows":                                                               builtPrompt(" Title\n", " ❯ Yes", " ❯ No"),
		"one option":                                                                    builtPrompt(" Title\n", " ❯ Yes"),
		"nine options":                                                                  builtPrompt(" Title\n", nine...),
		"numbers out of order":                                                          builtPrompt(" Title\n", " ❯ 1. One", "   3. Three", "   2. Two"),
		"numbers not from 1":                                                            builtPrompt(" Title\n", " ❯ 2. Two", "   3. Three"),
		"only some rows numbered":                                                       builtPrompt(" Title\n", " ❯ 1. One", "   Two"),
		"a row left of the row column":                                                  builtPrompt(" Title\n", "   ❯ Yes", "   No"),
		"a cursor on a wrapped line":                                                    builtPrompt(" Title\n", " ❯ Yes", "     ❯ more"),
		"first row without room for a cursor":                                           builtPrompt(" Title\n", "Yes", "❯ No"),
		"two blank lines under the options":                                             "────────────────────────────────────────\n Title\n\n ❯ Yes\n   No\n\n\n enter to confirm · esc to cancel\n",
		"a blank line inside the options":                                               "────────────────────────────────────────\n Title\n\n ❯ Yes\n\n   No\n\n enter to confirm · esc to cancel\n",
		"short pane: the cursor row is not in the run above the footer":                 "────────────────────────────────────────\n Title\n ❯ Yes\n   No\n more text\n enter to confirm · esc to cancel\n",
		"short pane: a second cursor mark in the heading":                               "────────────────────────────────────────\n ❯ Title\n ❯ Yes\n   No\n enter to confirm · esc to cancel\n",
		"short pane: no heading":                                                        "────────────────────────────────────────\n ❯ Yes\n   No\n enter to confirm · esc to cancel\n",
		"short pane: no rule":                                                           " Title\n ❯ Yes\n   No\n enter to confirm · esc to cancel\n",
		"short pane: one option":                                                        "────────────────────────────────────────\n Title\n ❯ Yes\n enter to confirm · esc to cancel\n",
		"short pane: a question dialog's wrapped footer":                                "────────────────────────────────────────\n Ask · Toppings\n ❯ Cheese\n   Ham\n ↑/↓ to navigate ·\n enter to confirm · esc to cancel\n",
		"short pane: under the real composer":                                           ccRealIdle + ccRealTrustShort,
		"no heading":                                                                    builtPrompt("", " ❯ Yes", "   No"),
		"no rule":                                                                       strings.SplitN(ccRealTrust, "\n", 3)[2],
		"a heading of thirteen lines":                                                   builtPrompt(thirteen, " ❯ Yes", "   No"),
		"the rule more than twenty lines up":                                            builtPrompt(strings.Repeat(" line\n\n", 11), " ❯ Yes", "   No"),
		"the rule is the composer's lower rule":                                         "────────────────────────────────────────\n❯ a draft\n" + builtPrompt(" Title\n", " ❯ Yes", "   No"),
		"a label over the limit":                                                        builtPrompt(" Title\n", " ❯ "+strings.Repeat("x", 201), "   No"),
	} {
		t.Run(name, func(t *testing.T) {
			setupInputHarness(t, screen).wantNotPending("claude-code")
		})
	}
	// Without numbers, a row that would not have fit on the line above may be
	// that row's wrapped tail.
	t.Run("an unnumbered row that may be a wrapped tail", func(t *testing.T) {
		screen := builtPrompt(" Title\n", " ❯ No, exit and leave it now", "   untouched", "   Yes")
		setupInputHarness(t, screen).wantNotPending("claude-code", "TMUX_STUB_WIDTH=30")
		if got := setupInputHarness(t, screen).readPrompt("claude-code", "TMUX_STUB_WIDTH=80"); !got.Pending || len(got.Options) != 3 {
			t.Errorf("at 80 columns the same rows are three options: %+v", got)
		}
	})
}

// The built layout itself is readable, so the negatives above fail for the
// reason they name.
func TestScreenPromptRead_BuiltLayoutIsReadable(t *testing.T) {
	got := setupInputHarness(t, builtPrompt(" Title\n", " ❯ Yes", "   No")).readPrompt("claude-code")
	if !got.Pending || got.Title != "Title" || got.Detail != "" || !reflect.DeepEqual(got.Options, []string{"Yes", "No"}) {
		t.Errorf("read = %+v", got)
	}
}

func TestScreenPromptRead_OnlyTheHarnessAloneAndOnlyClaudeCode(t *testing.T) {
	for name, env := range map[string]string{
		"no session":          "TMUX_STUB_MODE=absent",
		"two panes":           "TMUX_STUB_PANES=2",
		"two windows":         "TMUX_STUB_WINDOWS=2",
		"a shell in the pane": "TMUX_STUB_COMMAND=bash",
	} {
		t.Run(name, func(t *testing.T) {
			setupInputHarness(t, ccRealTrust).wantNotPending("claude-code", env)
		})
	}
	for _, runtime := range []string{"codex", "hermes", "nope"} {
		t.Run(runtime, func(t *testing.T) {
			h := setupInputHarness(t, ccRealTrust)
			h.wantNotPending(runtime)
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run for a harness that is not read: %s", h.read("argv.log"))
			}
		})
	}
	t.Run("copy-mode is left alone", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		h.write("mode", "1")
		h.wantNotPending("claude-code")
		if h.read("mode") != "1" {
			t.Error("the read left copy-mode")
		}
	})
	t.Run("the input lock is not needed", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock"))
		if got := h.readPrompt("claude-code"); got.ID != trustID {
			t.Errorf("read while something types: %+v", got)
		}
	})
}

// --- answer ----------------------------------------------------------------------

func TestScreenPromptAnswer_SecondRow(t *testing.T) {
	h := setupInputHarness(t, ccRealTrust, ccBuiltTrustSecond, ccRealIdle)
	out, stderr := h.runPrompt("answer", "claude-code", choice(trustID, 1))
	h.want(out, "sent", "key Down", "key Enter")
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	if got := h.read("lock.log"); got != "locked send-keys\nlocked send-keys\n" {
		t.Errorf("lock.log = %q, want both keys under the input lock", got)
	}
	if err := exec.Command("flock", "-n", filepath.Join(h.lockDir, "tmux-input.lock"), "true").Run(); err != nil {
		t.Errorf("the input lock is still held after the run: %v", err)
	}
	if got := h.read("size.log"); got != sizeWidenedAndRestored {
		t.Errorf("size.log = %q, want a resize then automatic sizing", got)
	}
}

func TestScreenPromptAnswer_CursorRow(t *testing.T) {
	h := setupInputHarness(t, ccRealTrust, ccRealIdle)
	out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0))
	h.want(out, "sent", "key Enter")
}

func TestScreenPromptAnswer_ThirdRowOfTheTranscribedPrompt(t *testing.T) {
	second := strings.Replace(strings.Replace(ccTranscribedResume, " ❯ 1.", "   1.", 1), "   2.", " ❯ 2.", 1)
	third := strings.Replace(strings.Replace(ccTranscribedResume, " ❯ 1.", "   1.", 1), "   3.", " ❯ 3.", 1)
	h := setupInputHarness(t, ccTranscribedResume, second, third, ccRealIdle)
	out, _ := h.runPrompt("answer", "claude-code", choice(resumeID, 2))
	h.want(out, "sent", "key Down", "key Down", "key Enter")
}

// Enter is pressed only with the cursor read on the chosen row. Once a key
// has gone out, a run that stops says partly_sent, never failed.
func TestScreenPromptAnswer_StopsWhenTheScreenIsNotAsExpected(t *testing.T) {
	for name, tc := range map[string]struct {
		screens []string
		id      string
		option  int
		token   string
		keys    []string
	}{
		"the cursor did not move":             {[]string{ccRealTrust, ccRealTrust}, trustID, 1, "partly_sent", []string{"key Down"}},
		"the prompt went away after Down":     {[]string{ccRealTrust, ccRealIdle}, trustID, 1, "partly_sent", []string{"key Down"}},
		"another prompt after Down":           {[]string{ccTranscribedResume, ccBuiltTrustSecond}, resumeID, 1, "partly_sent", []string{"key Down"}},
		"the cursor jumped two rows":          {[]string{ccTranscribedResume, strings.Replace(strings.Replace(ccTranscribedResume, " ❯ 1.", "   1.", 1), "   3.", " ❯ 3.", 1)}, resumeID, 1, "partly_sent", []string{"key Down"}},
		"no prompt on screen":                 {[]string{ccRealIdle}, trustID, 1, "not_on_screen", nil},
		"a question dialog on screen":         {[]string{ccFruit}, trustID, 1, "not_on_screen", nil},
		"another prompt on screen":            {[]string{ccTranscribedResume}, trustID, 1, "question_changed", nil},
		"an option the prompt does not have":  {[]string{ccRealTrust}, trustID, 2, "failed", nil},
		"an option above the cursor (no Up)":  {[]string{ccBuiltTrustSecond}, trustID, 0, "unsupported", nil},
		"blank screen":                        {[]string{""}, trustID, 0, "not_on_screen", nil},
		"prompt scrolled up, composer under":  {[]string{ccRealTrust + ccRealIdle}, trustID, 0, "not_on_screen", nil},
		"multiSelect Submit row (same words)": {[]string{toppings(0, "1001", "extra olives")}, trustID, 0, "not_on_screen", nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screens...)
			out, _ := h.runPrompt("answer", "claude-code", choice(tc.id, tc.option))
			h.want(out, tc.token, tc.keys...)
			if got := h.read("size.log"); got != sizeWidenedAndRestored {
				t.Errorf("size.log = %q, want automatic sizing restored", got)
			}
		})
	}
}

func TestScreenPromptAnswer_LocksAndSession(t *testing.T) {
	t.Run("input lock held", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock"))
		out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0))
		h.want(out, "busy")
		if h.read("argv.log") != "" {
			t.Errorf("tmux was run while the input lock was held: %s", h.read("argv.log"))
		}
	})
	t.Run("session restart in progress", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		holdLock(t, filepath.Join(h.lockDir, "session.lock"))
		out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0))
		h.want(out, "session_restart_in_progress")
	})
	t.Run("no session", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0), "TMUX_STUB_MODE=absent")
		h.want(out, "agent_session_absent")
	})
	for name, env := range map[string]string{"two panes": "TMUX_STUB_PANES=2", "a shell in the pane": "TMUX_STUB_COMMAND=bash"} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, ccRealTrust)
			out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0), env)
			h.want(out, "not_on_screen")
		})
	}
	t.Run("copy-mode is cancelled first", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust, ccRealIdle)
		h.write("mode", "1")
		out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0))
		h.want(out, "sent", "cancel", "key Enter")
	})
	t.Run("still in a mode after the cancel: nothing typed", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		h.write("mode", "1")
		out, _ := h.runPrompt("answer", "claude-code", choice(trustID, 0), "TMUX_STUB_MODE=mode-stuck")
		h.want(out, "not_on_screen", "cancel")
	})
}

func TestScreenPromptAnswer_UnsupportedHarnessAndMalformedInput(t *testing.T) {
	for _, runtime := range []string{"codex", "hermes"} {
		t.Run(runtime, func(t *testing.T) {
			h := setupInputHarness(t, ccRealTrust)
			out, _ := h.runPrompt("answer", runtime, choice(trustID, 0))
			h.want(out, "unsupported")
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run: %s", h.read("argv.log"))
			}
		})
	}
	for name, stdin := range map[string]string{
		"empty":               "",
		"not JSON":            "yes",
		"an array":            "[]",
		"no option":           `{"id":"` + trustID + `"}`,
		"an unknown field":    `{"id":"` + trustID + `","option":0,"text":"x"}`,
		"a question id":       `{"id":"toolu_01SyntheticAnswer","option":0}`,
		"option not a number": `{"id":"` + trustID + `","option":"1"}`,
		"option true":         `{"id":"` + trustID + `","option":true}`,
		"option negative":     `{"id":"` + trustID + `","option":-1}`,
		"option past eight":   `{"id":"` + trustID + `","option":8}`,
		"too large":           `{"id":"` + trustID + `","option":0}` + strings.Repeat(" ", 5000),
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, ccRealTrust)
			out, _ := h.runPrompt("answer", "claude-code", stdin)
			h.want(out, "failed")
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run: %s", h.read("argv.log"))
			}
		})
	}
	t.Run("unknown mode", func(t *testing.T) {
		h := setupInputHarness(t, ccRealTrust)
		out, _ := h.runPrompt("press", "claude-code", choice(trustID, 0))
		h.want(out, "failed")
	})
}

// What the screen shows goes to `read`'s stdout and nowhere else.
func TestScreenPrompt_ScreenTextStaysOutOfArgvStderrAndTheAnswerToken(t *testing.T) {
	const canary = "SYNTHETIC-SCREEN-TEXT-must-never-escape"
	screen := builtPrompt(" "+canary+" title\n\n "+canary+" detail\n", " ❯ "+canary+" one", "   "+canary+" two")
	second := strings.Replace(strings.Replace(screen, " ❯ ", "   ", 1), "   "+canary+" two", " ❯ "+canary+" two", 1)
	id := screenPromptID(canary+" title", canary+" detail", canary+" one", canary+" two")

	h := setupInputHarness(t, screen, second, "")
	wide := "TMUX_STUB_WIDTH=200" // the rows are long: at 80 columns the second could be a wrapped tail
	out, stderr := h.runPrompt("read", "claude-code", "", wide)
	if strings.Count(out, canary) != 4 {
		t.Fatalf("read does not carry the screen: %q", out)
	}
	answered, answerStderr := h.runPrompt("answer", "claude-code", choice(id, 1), wide)
	h.want(answered, "sent", "key Down", "key Enter")
	for what, text := range map[string]string{"read stderr": stderr, "answer stdout": answered, "answer stderr": answerStderr, "argv.log": h.read("argv.log"), "keys.log": h.read("keys.log")} {
		if strings.Contains(text, canary) {
			t.Errorf("%s carries screen text", what)
		}
	}
	// And no file of its own: the lock directory holds the lock only.
	entries, err := os.ReadDir(h.lockDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "tmux-input.lock" {
			t.Errorf("unexpected file %s", entry.Name())
		}
		if b, _ := os.ReadFile(filepath.Join(h.lockDir, entry.Name())); bytes.Contains(b, []byte(canary)) {
			t.Errorf("%s carries screen text", entry.Name())
		}
	}
}
