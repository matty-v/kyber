package agent_base_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run `kyber-session-input key` against the stub tmux of
// answer_question_test.go, through the harness of session_input_test.go.
// They prove which tmux call each key name becomes and when no key is sent.
// Nothing here proves a real TUI takes the keys: that is the acceptance run
// on real agents.

// The operator's screenshot of 2026-12-31, transcribed: the prompt no reader
// recognised. `key` does not read it; it is here so the tests send keys to
// the screen the action exists for.
const ccPermissionPromptTranscribed = `  Do you want to proceed?
  ❯ 1. Yes
    2. No

  ↑ 243 more lines
  tab to amend · esc to cancel
`

// sendKeysCalls returns the arguments of every tmux send-keys that typed a
// key (not the copy-mode cancel), each without the "tmux -u send-keys "
// prefix.
func sendKeysCalls(h *inputHarness) []string {
	var calls []string
	for _, line := range strings.Split(h.read("argv.log"), "\n") {
		if rest, ok := strings.CutPrefix(line, "tmux -u send-keys "); ok && !strings.Contains(rest, " -X ") {
			calls = append(calls, rest)
		}
	}
	return calls
}

// Every name on the list becomes exactly one send-keys call, aimed at the
// resolved pane: a named key by tmux's name for it, a digit or letter as
// that literal character.
func TestSessionInputKey_EachNameIsOneTmuxKey(t *testing.T) {
	want := map[string]string{
		"up": "-t %7 Up", "down": "-t %7 Down", "enter": "-t %7 Enter", "escape": "-t %7 Escape",
		"tab": "-t %7 Tab", "space": "-t %7 Space", "y": "-t %7 -l y", "n": "-t %7 -l n",
	}
	for _, digit := range "123456789" {
		want[string(digit)] = "-t %7 -l " + string(digit)
	}
	if len(want) != 17 {
		t.Fatalf("the list has %d names, want 17", len(want))
	}
	for name, call := range want {
		for _, runtime := range []string{"claude-code", "codex"} {
			t.Run(name+"/"+runtime, func(t *testing.T) {
				h := setupInputHarness(t, ccPermissionPromptTranscribed)
				out, stderr := h.run("key", runtime, name)
				if out != "sent\n" {
					t.Fatalf("stdout = %q, want sent", out)
				}
				if stderr != "" {
					t.Errorf("stderr = %q, want nothing", stderr)
				}
				if got := sendKeysCalls(h); len(got) != 1 || got[0] != call {
					t.Fatalf("send-keys calls = %q, want only %q", got, call)
				}
				// The key went out while the input lock was held, and the
				// lock is free afterwards.
				if got := h.read("lock.log"); got != "locked send-keys\n" {
					t.Errorf("lock.log = %q, want the key under the lock", got)
				}
				if err := exec.Command("flock", "-n", filepath.Join(h.lockDir, "tmux-input.lock"), "true").Run(); err != nil {
					t.Errorf("the input lock is still held after the run: %v", err)
				}
				// No screen is read and the window keeps its size.
				if got := h.read("size.log"); got != "" {
					t.Errorf("size.log = %q, want no resize", got)
				}
				for _, call := range []string{" capture-pane ", " paste-buffer ", " load-buffer ", " resize-window "} {
					if strings.Contains(h.read("argv.log"), call) {
						t.Errorf("tmux%swas run for a key: %s", call, h.read("argv.log"))
					}
				}
			})
		}
	}
}

// One trailing newline is part of how a name arrives, not of the name.
func TestSessionInputKey_OneTrailingNewlineIsStripped(t *testing.T) {
	h := setupInputHarness(t, ccPermissionPromptTranscribed)
	out, _ := h.run("key", "claude-code", "enter\n")
	h.want(out, "sent", "key Enter")
}

// A key is sent whatever the screen shows: a prompt no reader recognises, a
// dialog, the composer, nothing at all. That is the point of the action.
func TestSessionInputKey_SentWhateverTheScreenShows(t *testing.T) {
	for name, tc := range map[string]struct{ runtime, screen string }{
		"claude permission prompt": {"claude-code", ccPermissionPromptTranscribed},
		"claude question dialog":   {"claude-code", ccFruit},
		"claude idle composer":     {"claude-code", ccRealIdle},
		"claude working":           {"claude-code", ccRealWorking},
		"claude blank screen":      {"claude-code", ""},
		"codex answer screen":      {"codex", cxFruit},
		"codex idle composer":      {"codex", cxRealIdle},
		"codex blank screen":       {"codex", ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, tc.screen)
			out, _ := h.run("key", tc.runtime, "down")
			h.want(out, "sent", "key Down")
		})
	}
}

// Anything that is not exactly one name on the list is refused before the
// lock is taken or tmux is run: this action never types text.
func TestSessionInputKey_UnknownKeyIsNotSent(t *testing.T) {
	for name, stdin := range map[string]string{
		"empty":               "",
		"only a newline":      "\n",
		"a letter not listed": "q",
		"zero":                "0",
		"two digits":          "12",
		"two names":           "up down",
		"two lines":           "up\ndown",
		"two newlines":        "enter\n\n",
		"a carriage return":   "enter\r\n",
		"leading space":       " enter",
		"trailing space":      "enter ",
		"upper case":          "Enter",
		"tmux's own name":     "Escape",
		"another tmux key":    "C-c",
		"a tmux flag":         "-l",
		"a tmux option":       "-X",
		"text":                "yes please",
		"a control character": "\x1b",
		"not ASCII":           "é",
		"not UTF-8":           "\xe9",
		"far too long":        strings.Repeat("y", 4096),
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, ccPermissionPromptTranscribed)
			out, stderr := h.run("key", "claude-code", stdin)
			h.want(out, "failed")
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run for a key that is not on the list: %s", h.read("argv.log"))
			}
		})
	}
}

func TestSessionInputKey_InputLockHeld(t *testing.T) {
	h := setupInputHarness(t, ccPermissionPromptTranscribed)
	holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock"))
	out, _ := h.run("key", "claude-code", "enter")
	h.want(out, "busy")
	if h.read("argv.log") != "" {
		t.Errorf("tmux was run while the input lock was held: %s", h.read("argv.log"))
	}
}

func TestSessionInputKey_SessionRestartLockHeld(t *testing.T) {
	h := setupInputHarness(t, ccPermissionPromptTranscribed)
	holdLock(t, filepath.Join(h.lockDir, "session.lock"))
	out, _ := h.run("key", "claude-code", "enter")
	h.want(out, "session_restart_in_progress")
}

// The pane must be the harness alone, as for a message and an interrupt.
func TestSessionInputKey_SessionOrPaneAbsent(t *testing.T) {
	for name, env := range map[string]string{
		"no session":            "TMUX_STUB_MODE=absent",
		"two panes":             "TMUX_STUB_PANES=2",
		"two windows":           "TMUX_STUB_WINDOWS=2",
		"a shell in the pane":   "TMUX_STUB_COMMAND=bash",
		"another harness there": "TMUX_STUB_COMMAND=codex",
	} {
		t.Run(name, func(t *testing.T) {
			h := setupInputHarness(t, ccPermissionPromptTranscribed)
			out, _ := h.run("key", "claude-code", "enter", env)
			h.want(out, "agent_session_absent")
		})
	}
}

// tmux.conf has `mouse on`: a scroll leaves the pane in copy-mode, where a
// key would go to tmux.
func TestSessionInputKey_CopyModeIsCancelledFirst(t *testing.T) {
	t.Run("cancelled, then the key", func(t *testing.T) {
		h := setupInputHarness(t, ccPermissionPromptTranscribed)
		h.write("mode", "1")
		out, _ := h.run("key", "claude-code", "enter")
		h.want(out, "sent", "cancel", "key Enter")
	})
	t.Run("still in a mode after the cancel: no key", func(t *testing.T) {
		h := setupInputHarness(t, ccPermissionPromptTranscribed)
		h.write("mode", "1")
		out, _ := h.run("key", "claude-code", "enter", "TMUX_STUB_MODE=mode-stuck")
		h.want(out, "failed", "cancel")
	})
}

func TestSessionInputKey_UnsupportedHarness(t *testing.T) {
	for _, runtime := range []string{"hermes", "some-future-harness"} {
		t.Run(runtime, func(t *testing.T) {
			h := setupInputHarness(t, ccPermissionPromptTranscribed)
			out, _ := h.run("key", runtime, "enter")
			h.want(out, "unsupported")
			if h.read("argv.log") != "" {
				t.Errorf("tmux was run for an unsupported harness: %s", h.read("argv.log"))
			}
		})
	}
}
