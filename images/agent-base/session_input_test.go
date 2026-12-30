package agent_base_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests run kyber-session-input against the stub tmux of
// answer_question_test.go, which replays pane captures. The "real" captures
// there (Claude Code 2.1.353, Codex 0.179.0, width 80) are reused; the ones
// built here follow the same layout plus what was seen on real agents on
// 2026-12-30: while a turn runs Claude Code's footer and Codex's
// "• Working (" line say "esc to interrupt"; in a 42x13 pane Codex shows
// "← for agents · esc to interrupt" as its last line and no Working line.
// Nothing here proves a real TUI takes the keys: that is the acceptance run
// on real agents.

// --- built captures --------------------------------------------------------------

const ccWorking = `● Writing the essay about pineapples.
✻ Pondering… (12s · ↓ 1.2k tokens)
────────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt
`

// The agent wrote the phrase; the footer under the composer does not carry it.
const ccPhraseInTranscript = `● To stop me, press esc to interrupt.
  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt
────────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle)
`

// An old dialog scrolled up, with the composer under it: not a dialog.
const ccOldDialogOverIdle = ccFruit + ccIdle

const cxFooterOnlyWorking = `› Write a long essay about pineapples.
────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────
  ← for agents · esc to interrupt
`

// The phrase in the conversation: a quoted status line followed by a later
// message, and plain text right above the composer.
const cxPhraseInTranscript = `• Working (3s • esc to interrupt)
• That line above is what I print while busy: esc to interrupt.
  esc to interrupt
────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~
  ← for agents · ? for shortcuts
`

// The composer holds the phrase as a half-typed draft.
const cxPhraseInDraft = `────────────────────────────────────────────────────────────────────────────────
› please explain what esc to interrupt does
────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~
  ← for agents · ? for shortcuts
`

// --- harness -------------------------------------------------------------------

// inputHarness is the answer tests' stub tmux with a wrapper in front of it
// that notes, for every paste and key, whether tmux-input.lock was held.
type inputHarness struct {
	*answerHarness
}

func setupInputHarness(t *testing.T, screens ...string) *inputHarness {
	t.Helper()
	h := setupAnswerHarness(t, screens...)
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not available")
	}
	stubBin := strings.SplitN(h.pathEnv, ":", 2)[0]
	wrapBin := filepath.Join(filepath.Dir(stubBin), "wrapbin")
	if err := os.MkdirAll(wrapBin, 0o755); err != nil {
		t.Fatal(err)
	}
	writeStub(t, filepath.Join(wrapBin, "tmux"), `#!/bin/bash
case "$2" in
    paste-buffer|send-keys)
        if flock -n "`+filepath.Join(h.lockDir, "tmux-input.lock")+`" true 2>/dev/null; then
            echo "unlocked $2" >> "`+h.stub+`/lock.log"
        else
            echo "locked $2" >> "`+h.stub+`/lock.log"
        fi
        ;;
esac
exec "`+filepath.Join(stubBin, "tmux")+`" "$@"
`)
	h.pathEnv = wrapBin + ":" + h.pathEnv
	return &inputHarness{h}
}

// run executes kyber-session-input and returns its stdout and stderr.
func (h *inputHarness) run(mode, runtime, stdin string, extraEnv ...string) (string, string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := filepath.Join(dispatchRepoRoot(h.t), "images/agent-base/scripts/kyber-session-input")
	cmd := exec.CommandContext(ctx, script, mode, runtime)
	command := "claude"
	if runtime == "codex" {
		command = "codex"
	}
	cmd.Env = append(os.Environ(),
		"PATH="+h.pathEnv,
		"HOME="+h.home,
		"KYBER_JOBS_LOCK_DIR="+h.lockDir,
		"KYBER_JOBS_TMUX_SESSION=agent",
		"KYBER_ANSWER_WAIT_SCALE=0.02",
		"TMUX_STUB_COMMAND="+command,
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

const sizeWidenedAndRestored = "resize 120x50\nauto\n"

// --- message -------------------------------------------------------------------

func TestSessionInputMessage_SentWhenIdle(t *testing.T) {
	for runtime, screen := range map[string]string{"claude-code": ccIdle, "codex": cxIdle} {
		t.Run(runtime, func(t *testing.T) {
			h := setupInputHarness(t, screen)
			out, stderr := h.run("message", runtime, "Reply with only: KIWI\nand nothing else")
			h.want(out, "sent", "paste", "key Enter")
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
			if got := h.pasted(0); got != "Reply with only: KIWI\nand nothing else" {
				t.Errorf("pasted %q", got)
			}
			// The paste and the Enter both happened while the input lock was held.
			if got := h.read("lock.log"); got != "locked paste-buffer\nlocked send-keys\n" {
				t.Errorf("lock.log = %q, want the paste and the Enter under the lock", got)
			}
			if !strings.Contains(h.read("argv.log"), "paste-buffer -p -d -b kyber-input-") {
				t.Errorf("expected a bracketed paste from a buffer of its own: %s", h.read("argv.log"))
			}
			if err := exec.Command("flock", "-n", filepath.Join(h.lockDir, "tmux-input.lock"), "true").Run(); err != nil {
				t.Errorf("the input lock is still held after the run: %v", err)
			}
			if got := h.read("size.log"); got != sizeWidenedAndRestored {
				t.Errorf("size.log = %q, want a resize then automatic sizing", got)
			}
		})
	}
}

// Always sent, whatever the harness is doing: a running turn (Claude Code
// queues it, Codex takes it into the turn) and Codex's ordinary view while a
// question waits (its composer stays usable).
func TestSessionInputMessage_SentWhileWorkingOrAQuestionWaits(t *testing.T) {
	for name, tc := range map[string]struct{ runtime, screen string }{
		"claude working":                     {"claude-code", ccWorking},
		"claude old dialog over the prompt":  {"claude-code", ccOldDialogOverIdle},
		"claude survey":                      {"claude-code", ccSurvey},
		"codex working":                      {"codex", cxMainNative},
		"codex question pending, main view":  {"codex", cxMainQueued},
		"codex question pending, small pane": {"codex", cxMain("Pick a fruit?", "Apple", "Banana")},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screen)
			out, _ := h.run("message", tc.runtime, "hello")
			h.want(out, "sent", "paste", "key Enter")
		})
	}
}

func TestSessionInputMessage_DialogOpen(t *testing.T) {
	for name, tc := range map[string]struct{ runtime, screen string }{
		"claude question":             {"claude-code", ccFruit},
		"claude free row focused":     {"claude-code", ccColourFocused},
		"claude multiSelect":          {"claude-code", ccToppings},
		"claude submit screen":        {"claude-code", ccSubmit},
		"claude wrapped footer":       {"claude-code", ccNarrow},
		"claude other esc-to-cancel":  {"claude-code", "  Do you want to run this command?\n  ❯ 1. Yes\n    2. No\n  Esc to cancel · Tab to amend\n"},
		"codex answer screen":         {"codex", cxFruit},
		"codex answer screen, 2 of 2": {"codex", cxDrink},
		"codex answer screen, typed":  {"codex", cxColourPasted},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screen)
			out, _ := h.run("message", tc.runtime, "hello")
			h.want(out, "dialog_open")
			if got := h.read("size.log"); got != sizeWidenedAndRestored {
				t.Errorf("size.log = %q, want automatic sizing restored after a refusal", got)
			}
		})
	}
}

func TestSessionInput_InputLockHeld(t *testing.T) {
	for _, mode := range []string{"message", "interrupt"} {
		t.Run(mode, func(t *testing.T) {
			h := setupInputHarness(t, ccWorking)
			holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock"))
			out, _ := h.run(mode, "claude-code", "hello")
			h.want(out, "busy")
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run while the input lock was held: %s", h.read("argv.log"))
			}
		})
	}
}

func TestSessionInput_SessionRestartLockHeld(t *testing.T) {
	for _, mode := range []string{"message", "interrupt"} {
		t.Run(mode, func(t *testing.T) {
			h := setupInputHarness(t, ccWorking)
			holdLock(t, filepath.Join(h.lockDir, "session.lock"))
			out, _ := h.run(mode, "claude-code", "hello")
			h.want(out, "session_restart_in_progress")
		})
	}
	t.Run("a session.lock nobody holds is fine", func(t *testing.T) {
		h := setupInputHarness(t, ccIdle)
		if err := os.WriteFile(filepath.Join(h.lockDir, "session.lock"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		out, _ := h.run("message", "claude-code", "hello")
		h.want(out, "sent", "paste", "key Enter")
	})
}

func TestSessionInput_SessionOrPaneAbsent(t *testing.T) {
	for name, env := range map[string]string{
		"no session":            "TMUX_STUB_MODE=absent",
		"two panes":             "TMUX_STUB_PANES=2",
		"two windows":           "TMUX_STUB_WINDOWS=2",
		"a shell in the pane":   "TMUX_STUB_COMMAND=bash",
		"another harness there": "TMUX_STUB_COMMAND=codex",
	} {
		for _, mode := range []string{"message", "interrupt"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				h := setupInputHarness(t, ccWorking)
				out, _ := h.run(mode, "claude-code", "hello", env)
				h.want(out, "agent_session_absent")
			})
		}
	}
	t.Run("the allowlist can be set per pod", func(t *testing.T) {
		h := setupInputHarness(t, ccIdle)
		out, _ := h.run("message", "claude-code", "hello", "TMUX_STUB_COMMAND=claude-next", "KYBER_ANSWER_HARNESS_COMMANDS=claude, claude-next")
		h.want(out, "sent", "paste", "key Enter")
	})
	t.Run("codex: the native binary's name", func(t *testing.T) {
		h := setupInputHarness(t, cxIdle)
		out, _ := h.run("message", "codex", "hello", "TMUX_STUB_COMMAND=codex-x86_64-unknown-linux-musl")
		h.want(out, "sent", "paste", "key Enter")
	})
}

func TestSessionInput_CopyModeIsCancelledFirst(t *testing.T) {
	t.Run("message", func(t *testing.T) {
		h := setupInputHarness(t, ccIdle)
		h.write("mode", "1")
		out, _ := h.run("message", "claude-code", "hello")
		h.want(out, "sent", "cancel", "paste", "key Enter")
	})
	t.Run("interrupt", func(t *testing.T) {
		h := setupInputHarness(t, ccWorking)
		h.write("mode", "1")
		out, _ := h.run("interrupt", "claude-code", "")
		h.want(out, "interrupted", "cancel", "key Escape")
	})
	t.Run("still in a mode after the cancel: nothing typed", func(t *testing.T) {
		h := setupInputHarness(t, ccIdle)
		h.write("mode", "1")
		out, _ := h.run("message", "claude-code", "hello", "TMUX_STUB_MODE=mode-stuck")
		h.want(out, "failed", "cancel")
	})
}

// Every capture, key and paste goes to the pane id resolved at the start.
func TestSessionInput_TargetsTheResolvedPane(t *testing.T) {
	h := setupInputHarness(t, ccIdle)
	out, _ := h.run("message", "claude-code", "hello")
	h.want(out, "sent", "paste", "key Enter")
	resolved := false
	for _, line := range strings.Split(strings.TrimSpace(h.read("argv.log")), "\n") {
		if !strings.HasPrefix(line, "tmux -u ") {
			t.Errorf("tmux run without -u: %q", line)
		}
		switch {
		case strings.Contains(line, " has-session -t =agent"), strings.Contains(line, " delete-buffer "), strings.Contains(line, " load-buffer "):
		case strings.Contains(line, " -t =agent: "):
			if resolved {
				t.Errorf("the session was resolved a second time: %q", line)
			}
			resolved = true
		case !strings.Contains(line, " -t %7"):
			t.Errorf("not aimed at the resolved pane: %q", line)
		}
	}
	if !resolved {
		t.Error("the pane was never resolved from =agent:")
	}
}

func TestSessionInputMessage_BadText(t *testing.T) {
	for name, text := range map[string]string{
		"empty":            "",
		"blank":            " \n\t ",
		"only controls":    "\x1b\x00\x07",
		"over 4000 bytes":  strings.Repeat("a", 4001),
		"not UTF-8":        "caf\xe9",
		"far too long":     strings.Repeat("a", 70*1024),
		"multibyte, 4002b": strings.Repeat("é", 2001),
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, ccIdle)
			out, _ := h.run("message", "claude-code", text)
			h.want(out, "failed")
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run for text that cannot be sent: %s", h.read("argv.log"))
			}
		})
	}
	t.Run("exactly 4000 bytes is sent", func(t *testing.T) {
		h := setupInputHarness(t, ccIdle)
		out, _ := h.run("message", "claude-code", strings.Repeat("a", 4000))
		h.want(out, "sent", "paste", "key Enter")
	})
}

func TestSessionInputMessage_ControlCharactersAreNotPasted(t *testing.T) {
	h := setupInputHarness(t, ccIdle)
	out, _ := h.run("message", "claude-code", "  teal\x1b[201~\r\n\x03and\tmore\x00\n")
	h.want(out, "sent", "paste", "key Enter")
	if got := h.pasted(0); got != "teal[201~\nand\tmore" {
		t.Errorf("pasted %q", got)
	}
}

func TestSessionInputMessage_PasteFails(t *testing.T) {
	h := setupInputHarness(t, ccIdle)
	out, _ := h.run("message", "claude-code", "hello", "TMUX_STUB_MODE=paste-fail")
	h.want(out, "failed") // and no Enter
	if h.read("buffer") != "" {
		t.Error("the paste buffer was left behind")
	}
}

// inputCanary stands in for the operator's message and for screen text.
const inputCanary = "SYNTHETIC-MESSAGE-TEXT-must-never-escape"

func TestSessionInput_TextStaysOutOfArgvStdoutAndStderr(t *testing.T) {
	check := func(t *testing.T, h *inputHarness, out, stderr string) {
		t.Helper()
		if stderr != "" {
			t.Errorf("stderr = %q, want nothing", stderr)
		}
		for where, content := range map[string]string{"stdout": out, "stderr": stderr, "tmux argv": h.read("argv.log"), "key log": h.read("keys.log")} {
			if strings.Contains(content, inputCanary) {
				t.Errorf("message or screen text in %s: %q", where, content)
			}
		}
		entries, err := os.ReadDir(h.lockDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if b, _ := os.ReadFile(filepath.Join(h.lockDir, entry.Name())); len(b) != 0 {
				t.Errorf("%s has content", entry.Name())
			}
		}
	}
	screen := "● " + inputCanary + "\n" + ccIdle
	t.Run("sent", func(t *testing.T) {
		h := setupInputHarness(t, screen)
		out, stderr := h.run("message", "claude-code", inputCanary)
		h.want(out, "sent", "paste", "key Enter")
		check(t, h, out, stderr)
		if got := h.pasted(0); got != inputCanary {
			t.Errorf("the text did not reach the paste buffer: %q", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		h := setupInputHarness(t, "  "+inputCanary+"\n"+ccFruit)
		out, stderr := h.run("message", "claude-code", inputCanary)
		h.want(out, "dialog_open")
		check(t, h, out, stderr)
	})
	t.Run("too long", func(t *testing.T) {
		h := setupInputHarness(t, screen)
		out, stderr := h.run("message", "claude-code", strings.Repeat(inputCanary, 200))
		h.want(out, "failed")
		check(t, h, out, stderr)
	})
	t.Run("interrupt", func(t *testing.T) {
		h := setupInputHarness(t, "● "+inputCanary+"\n"+ccWorking)
		out, stderr := h.run("interrupt", "claude-code", inputCanary)
		h.want(out, "interrupted", "key Escape")
		check(t, h, out, stderr)
	})
	t.Run("bad arguments", func(t *testing.T) {
		h := setupInputHarness(t, screen)
		out, stderr := h.run(inputCanary, "claude-code", inputCanary)
		h.want(out, "failed")
		check(t, h, out, stderr)
	})
}

// --- interrupt -----------------------------------------------------------------

func TestSessionInputInterrupt_WorkingGetsOneEscape(t *testing.T) {
	for name, tc := range map[string]struct{ runtime, screen string }{
		"claude footer":                         {"claude-code", ccWorking},
		"codex Working line":                    {"codex", cxMainNative},
		"codex Working line, question queued":   {"codex", cxMainQueued},
		"codex footer only (small pane)":        {"codex", cxFooterOnlyWorking},
		"codex Working line under a quoted one": {"codex", "• Working (3s • esc to interrupt)\n" + cxMainNative},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screen)
			out, stderr := h.run("interrupt", tc.runtime, "")
			h.want(out, "interrupted", "key Escape")
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
			if got := h.read("lock.log"); got != "locked send-keys\n" {
				t.Errorf("lock.log = %q, want the Escape under the lock", got)
			}
			if got := h.read("size.log"); got != sizeWidenedAndRestored {
				t.Errorf("size.log = %q, want a resize then automatic sizing", got)
			}
		})
	}
}

// Escape is never sent to a harness that is not working: an idle Codex that
// gets it twice opens its history view (seen on a real agent).
func TestSessionInputInterrupt_NotWorkingGetsNoKey(t *testing.T) {
	for name, tc := range map[string]struct{ runtime, screen string }{
		"claude idle":                         {"claude-code", ccIdle},
		"claude survey":                       {"claude-code", ccSurvey},
		"claude phrase in the conversation":   {"claude-code", ccPhraseInTranscript},
		"claude old dialog over the prompt":   {"claude-code", ccOldDialogOverIdle},
		"claude blank screen":                 {"claude-code", ""},
		"codex idle":                          {"codex", cxIdle},
		"codex phrase in the conversation":    {"codex", cxPhraseInTranscript},
		"codex phrase in the composer":        {"codex", cxPhraseInDraft},
		"codex blank screen":                  {"codex", ""},
		"codex Working line without composer": {"codex", "• Working (3s • esc to interrupt)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screen)
			out, _ := h.run("interrupt", tc.runtime, "")
			h.want(out, "not_working")
			if got := h.read("size.log"); got != sizeWidenedAndRestored {
				t.Errorf("size.log = %q, want automatic sizing restored", got)
			}
		})
	}
}

// Escape would cancel the dialog, so a dialog is refused even though the
// screen may also say the harness is working.
func TestSessionInputInterrupt_DialogOpen(t *testing.T) {
	for name, tc := range map[string]struct{ runtime, screen string }{
		"claude question":     {"claude-code", ccFruit},
		"claude wrapped":      {"claude-code", ccNarrow},
		"codex answer screen": {"codex", cxFruit},
		"codex next question": {"codex", cxDrink},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screen)
			out, _ := h.run("interrupt", tc.runtime, "")
			h.want(out, "dialog_open")
		})
	}
}

func TestSessionInputInterrupt_WindowWithItsOwnSizeKeepsIt(t *testing.T) {
	h := setupInputHarness(t, ccWorking)
	h.write("window-size", "window-size manual\n")
	out, _ := h.run("interrupt", "claude-code", "")
	h.want(out, "interrupted", "key Escape")
	if got := h.read("size.log"); got != "resize 120x50\n" {
		t.Errorf("size.log = %q, want no change to the window's own setting", got)
	}
}

func TestSessionInput_UnsupportedHarness(t *testing.T) {
	for _, runtime := range []string{"hermes", "some-future-harness"} {
		for _, mode := range []string{"message", "interrupt"} {
			t.Run(runtime+"/"+mode, func(t *testing.T) {
				h := setupInputHarness(t, ccWorking)
				out, _ := h.run(mode, runtime, "hello")
				h.want(out, "unsupported")
				if h.read("argv.log") != "" {
					t.Errorf("tmux was run for an unsupported harness: %s", h.read("argv.log"))
				}
			})
		}
	}
}

func TestSessionInput_BadArguments(t *testing.T) {
	h := setupInputHarness(t, ccWorking)
	script := filepath.Join(dispatchRepoRoot(t), "images/agent-base/scripts/kyber-session-input")
	for _, args := range [][]string{{}, {"message"}, {"type", "claude-code"}, {"interrupt", "claude-code", "now"}} {
		cmd := exec.Command(script, args...)
		cmd.Env = append(os.Environ(), "PATH="+h.pathEnv, "KYBER_JOBS_LOCK_DIR="+h.lockDir)
		out, err := cmd.Output()
		if err != nil || string(out) != "failed\n" {
			t.Errorf("%q: stdout %q, err %v; want failed", args, out, err)
		}
	}
	if h.read("argv.log") != "" {
		t.Errorf("tmux was run: %s", h.read("argv.log"))
	}
}
