package agent_base_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// compactScriptPath is the absolute path to kyber-compact-session. It
// sources kyber-tmux-paste.sh from its own directory, so running it
// straight out of the repo exercises the same resolution the image uses.
func compactScriptPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(dispatchRepoRoot(t), "images/agent-base/scripts/kyber-compact-session")
}

// compactHarness scaffolds a lock dir and a stubbed tmux, then runs the
// compact script against them. Deliberately leaner than dispatchHarness:
// this script has no prompt files, no event POST, and no cron markers.
type compactHarness struct {
	t       *testing.T
	root    string
	lockDir string
	tmuxLog string
	pathEnv string
}

func setupCompactHarness(t *testing.T) *compactHarness {
	t.Helper()
	root := t.TempDir()
	lockDir := filepath.Join(root, "lock")
	stubBin := filepath.Join(root, "stubbin")
	for _, d := range []string{lockDir, stubBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tmuxLog := filepath.Join(root, "tmux.log")

	// Same stub contract as the dispatcher's, so both scripts are tested
	// against one behavioral model of tmux.
	writeStub(t, filepath.Join(stubBin, "tmux"), `#!/bin/bash
echo "tmux $*" >> "`+tmuxLog+`"
[ "$1" = "-u" ] && shift
case "$1" in
    has-session)
        [ "${TMUX_STUB_MODE:-ok}" = "absent" ] && exit 1
        exit 0
        ;;
    load-buffer)
        cat >/dev/null
        [ "${TMUX_STUB_MODE:-ok}" = "load-fail" ] && exit 1
        exit 0
        ;;
    paste-buffer)
        [ "${TMUX_STUB_MODE:-ok}" = "paste-fail" ] && exit 1
        exit 0
        ;;
    send-keys)
        [ "${TMUX_STUB_MODE:-ok}" = "enter-fail" ] && exit 1
        exit 0
        ;;
esac
exit 0
`)
	writeStub(t, filepath.Join(stubBin, "sleep"), `#!/bin/bash
exit 0
`)

	return &compactHarness{
		t:       t,
		root:    root,
		lockDir: lockDir,
		tmuxLog: tmuxLog,
		pathEnv: stubBin + ":" + os.Getenv("PATH"),
	}
}

// run invokes the compact script, returning combined output and exit code.
func (h *compactHarness) run(args []string, extraEnv ...string) (string, int) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{compactScriptPath(h.t)}, args...)...)
	cmd.Env = append(os.Environ(),
		"PATH="+h.pathEnv,
		"KYBER_JOBS_LOCK_DIR="+h.lockDir,
		"KYBER_JOBS_TMUX_SESSION=agent",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		h.t.Fatalf("run: %v", err)
	}
	return string(out), code
}

// tmuxCalls returns the recorded tmux invocations.
func (h *compactHarness) tmuxCalls() string {
	b, err := os.ReadFile(h.tmuxLog)
	if err != nil {
		return ""
	}
	return string(b)
}

// TestCompact_DefaultsToSlashCompact: invoked with no argument, the script
// sends "/compact". Both shipped runtimes pass it explicitly, but the
// default is what makes the script usable by hand during an incident.
func TestCompact_DefaultsToSlashCompact(t *testing.T) {
	h := setupCompactHarness(t)
	out, code := h.run(nil)
	if code != 0 {
		t.Fatalf("exit: got %d, want 0 (out: %s)", code, out)
	}
	calls := h.tmuxCalls()
	if !strings.Contains(calls, "load-buffer") {
		t.Errorf("expected a load-buffer call, got: %s", calls)
	}
	if !strings.Contains(out, "/compact") {
		t.Errorf("expected the sent command in stdout, got: %s", out)
	}
}

// TestCompact_UsesBracketedPaste is the load-bearing assertion of this
// file. Codex's TUI absorbs a bare send-keys burst's trailing Enter, which
// strands the command in its editor and makes compaction silently do
// nothing. The delivery MUST be paste-buffer with -p (explicit paste-end
// marker) and a SEPARATE Enter.
func TestCompact_UsesBracketedPaste(t *testing.T) {
	h := setupCompactHarness(t)
	if _, code := h.run(nil); code != 0 {
		t.Fatalf("exit: got %d, want 0", code)
	}
	calls := h.tmuxCalls()
	if !strings.Contains(calls, "paste-buffer -p") {
		t.Errorf("expected bracketed paste (paste-buffer -p), got: %s", calls)
	}
	if !strings.Contains(calls, "send-keys -t agent Enter") {
		t.Errorf("expected a separate Enter keystroke, got: %s", calls)
	}
}

// TestCompact_CustomCommandText: the command is an argument so a runtime
// whose slash command diverges needs no new script.
func TestCompact_CustomCommandText(t *testing.T) {
	h := setupCompactHarness(t)
	out, code := h.run([]string{"/summarize"})
	if code != 0 {
		t.Fatalf("exit: got %d, want 0 (out: %s)", code, out)
	}
	if !strings.Contains(out, "/summarize") {
		t.Errorf("expected the custom command in stdout, got: %s", out)
	}
}

// TestCompact_SessionAbsentIsExit4: no tmux session means no live context.
// This must be a non-zero exit — the control-plane turns it into a visible
// error rather than a 200 that implies compaction happened.
func TestCompact_SessionAbsentIsExit4(t *testing.T) {
	h := setupCompactHarness(t)
	out, code := h.run(nil, "TMUX_STUB_MODE=absent")
	if code != 4 {
		t.Errorf("exit: got %d, want 4 (out: %s)", code, out)
	}
	if strings.Contains(h.tmuxCalls(), "load-buffer") {
		t.Error("must not attempt a paste when the session is absent")
	}
}

// TestCompact_SessionLockHeldIsExit3: a compact must not race the restart
// handler's kill+relaunch — the session it would paste into is about to be
// destroyed. Same guard the cron dispatcher honors (#128 / #135 D9).
func TestCompact_SessionLockHeldIsExit3(t *testing.T) {
	h := setupCompactHarness(t)
	lockPath := filepath.Join(h.lockDir, "session.lock")
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Hold the flock from a background process for the duration of the run.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	holder := exec.CommandContext(ctx, "flock", lockPath, "sleep", "5")
	if err := holder.Start(); err != nil {
		t.Fatalf("start lock holder: %v", err)
	}
	defer func() {
		_ = holder.Process.Kill()
		_ = holder.Wait()
	}()
	// Give flock a moment to actually acquire before racing it.
	waitForLockHeld(t, lockPath)

	out, code := h.run(nil)
	if code != 3 {
		t.Errorf("exit: got %d, want 3 (out: %s)", code, out)
	}
	if strings.Contains(h.tmuxCalls(), "load-buffer") {
		t.Error("must not paste while a session restart is in progress")
	}
}

// waitForLockHeld blocks until flock reports the lock as taken, so the test
// isn't racing the helper process's startup.
func waitForLockHeld(t *testing.T, lockPath string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		// `flock -n <file> true` exits non-zero when the lock is held.
		if err := exec.Command("flock", "-n", lockPath, "true").Run(); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("lock holder never acquired the lock")
}

// TestCompact_DeliveryFailuresAreExit5 covers each tmux failure mode. The
// distinct exit code matters: 5 means "the session is there but tmux
// refused", which is a different operator response than 3 or 4.
func TestCompact_DeliveryFailuresAreExit5(t *testing.T) {
	for _, mode := range []string{"load-fail", "paste-fail", "enter-fail"} {
		t.Run(mode, func(t *testing.T) {
			h := setupCompactHarness(t)
			out, code := h.run(nil, "TMUX_STUB_MODE="+mode)
			if code != 5 {
				t.Errorf("exit: got %d, want 5 (out: %s)", code, out)
			}
			if !strings.Contains(out, "delivery failed") {
				t.Errorf("expected a delivery-failed message, got: %s", out)
			}
		})
	}
}

// TestCompact_TooManyArgsIsExit2 guards the usage check.
func TestCompact_TooManyArgsIsExit2(t *testing.T) {
	h := setupCompactHarness(t)
	_, code := h.run([]string{"/compact", "extra"})
	if code != 2 {
		t.Errorf("exit: got %d, want 2", code)
	}
}

// TestCompact_EmptyCommandIsExit2: an empty argument would paste nothing
// and then press Enter, submitting whatever the operator had half-typed in
// the agent's input box. Refuse instead.
func TestCompact_EmptyCommandIsExit2(t *testing.T) {
	h := setupCompactHarness(t)
	_, code := h.run([]string{""})
	if code != 2 {
		t.Errorf("exit: got %d, want 2", code)
	}
	if strings.Contains(h.tmuxCalls(), "load-buffer") {
		t.Error("must not paste an empty command")
	}
}

// TestCompact_NoSessionLockFileIsFine: a fresh pod has never restarted its
// session, so session.lock doesn't exist yet. That must not be read as
// "locked" — the guard is `[ -f ] && ! flock`, and an inverted check here
// would make compaction impossible until the first restart.
func TestCompact_NoSessionLockFileIsFine(t *testing.T) {
	h := setupCompactHarness(t)
	if _, err := os.Stat(filepath.Join(h.lockDir, "session.lock")); !os.IsNotExist(err) {
		t.Fatal("precondition: session.lock should not exist")
	}
	out, code := h.run(nil)
	if code != 0 {
		t.Errorf("exit: got %d, want 0 (out: %s)", code, out)
	}
}

// --- the shared paste helper: input lock and stdin entry point ------------------

func pasteHelperPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(dispatchRepoRoot(t), "images/agent-base/scripts/kyber-tmux-paste.sh")
}

// TestPaste_TakesAndReleasesTheInputLock: kyber_tmux_paste serialises with
// the answerer through tmux-input.lock, and does not keep it afterwards.
func TestPaste_TakesAndReleasesTheInputLock(t *testing.T) {
	h := setupCompactHarness(t)
	lockPath := filepath.Join(h.lockDir, "tmux-input.lock")
	if out, code := h.run(nil); code != 0 {
		t.Fatalf("exit: got %d, want 0 (out: %s)", code, out)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("the input lock file was not created: %v", err)
	}
	if err := exec.Command("flock", "-n", lockPath, "true").Run(); err != nil {
		t.Errorf("the input lock is still held after the paste: %v", err)
	}
}

// TestPaste_HoldsTheLockAcrossPasteAndEnter: the stub's Enter checks, from
// inside the helper's critical section, that nobody else can take the lock.
func TestPaste_HoldsTheLockAcrossPasteAndEnter(t *testing.T) {
	h := setupCompactHarness(t)
	lockPath := filepath.Join(h.lockDir, "tmux-input.lock")
	stubBin := strings.SplitN(h.pathEnv, ":", 2)[0]
	seen := filepath.Join(h.root, "lock-state")
	writeStub(t, filepath.Join(stubBin, "tmux"), `#!/bin/bash
case "$1" in
    load-buffer) cat >/dev/null ;;
esac
case "$1" in
    load-buffer|paste-buffer|send-keys)
        # flock opens the file anew, so this succeeds only if the helper's
        # lock is NOT held.
        if flock -n "`+lockPath+`" true; then echo "$1 free"; else echo "$1 held"; fi >> "`+seen+`"
        ;;
esac
exit 0
`)
	if out, code := h.run(nil); code != 0 {
		t.Fatalf("exit: got %d, want 0 (out: %s)", code, out)
	}
	b, _ := os.ReadFile(seen)
	if got, want := string(b), "load-buffer held\npaste-buffer held\nsend-keys held\n"; got != want {
		t.Errorf("lock state during delivery:\n%s\nwant:\n%s", got, want)
	}
}

// TestPaste_InputLockHeldIsExit5: while an answer's key sequence holds the
// lock the paste waits, and gives up with its own reason rather than typing
// into the middle of it.
func TestPaste_InputLockHeldIsExit5(t *testing.T) {
	h := setupCompactHarness(t)
	holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock"))
	out, code := h.run(nil, "KYBER_TMUX_INPUT_LOCK_WAIT=0.2")
	if code != 5 || !strings.Contains(out, "tmux_input_busy") {
		t.Errorf("exit %d, out %q; want 5 and tmux_input_busy", code, out)
	}
	if strings.Contains(h.tmuxCalls(), "load-buffer") || strings.Contains(h.tmuxCalls(), "send-keys") {
		t.Errorf("typed while the input lock was held: %s", h.tmuxCalls())
	}
}

// TestPaste_WaitsForTheInputLock: a holder that lets go within the wait does
// not cost the delivery.
func TestPaste_WaitsForTheInputLock(t *testing.T) {
	h := setupCompactHarness(t)
	lockPath := filepath.Join(h.lockDir, "tmux-input.lock")
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	holder := exec.Command("flock", lockPath, "/bin/sleep", "1")
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Wait() }()
	waitForLockHeld(t, lockPath)
	out, code := h.run(nil, "KYBER_TMUX_INPUT_LOCK_WAIT=8")
	if code != 0 || !strings.Contains(h.tmuxCalls(), "send-keys -t agent Enter") {
		t.Errorf("exit %d, out %q, calls %q; want a delivery after the wait", code, out, h.tmuxCalls())
	}
}

// TestPaste_UnusableLockDirectoryStillDelivers: with no lock directory the
// helper behaves as it did before the lock existed.
func TestPaste_UnusableLockDirectoryStillDelivers(t *testing.T) {
	h := setupCompactHarness(t)
	out, code := h.run(nil, "KYBER_JOBS_LOCK_DIR="+filepath.Join(h.root, "missing", "lock"))
	if code != 0 {
		t.Fatalf("exit: got %d, want 0 (out: %s)", code, out)
	}
	if !strings.Contains(h.tmuxCalls(), "paste-buffer -p") || !strings.Contains(h.tmuxCalls(), "send-keys -t agent Enter") {
		t.Errorf("expected an unlocked delivery, got: %s", h.tmuxCalls())
	}
}

// runPasteStdin runs the helper's stdin entry point.
func runPasteStdin(t *testing.T, h *compactHarness, stdin string, args []string, extraEnv ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{pasteHelperPath(t)}, args...)...)
	cmd.Env = append(append(os.Environ(), "PATH="+h.pathEnv, "KYBER_JOBS_LOCK_DIR="+h.lockDir), extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	return string(out), code
}

// TestPasteStdin_PastesWithoutEnterOrLock: the answerer's entry point is the
// same bracketed paste, with no Enter (the answerer sends its own keys) and
// no lock (the answerer already holds it; taking it again would deadlock).
func TestPasteStdin_PastesWithoutEnterOrLock(t *testing.T) {
	h := setupCompactHarness(t)
	const secret = "SYNTHETIC-PASTE-TEXT"
	holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock")) // must not matter
	out, code := runPasteStdin(t, h, secret, []string{"--stdin", "%7", "kyber-answer-1-abc"})
	if code != 0 || out != "" {
		t.Fatalf("exit %d, output %q; want 0 and no output", code, out)
	}
	want := "tmux -u load-buffer -b kyber-answer-1-abc -\ntmux -u paste-buffer -p -d -b kyber-answer-1-abc -t %7\n"
	if got := h.tmuxCalls(); got != want {
		t.Errorf("tmux calls:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(h.tmuxCalls(), secret) {
		t.Error("the pasted text appeared in a tmux argv")
	}
}

// TestPasteStdin_FailuresDeleteTheBuffer: a failed paste must not leave the
// answer text behind in a tmux buffer.
func TestPasteStdin_FailuresDeleteTheBuffer(t *testing.T) {
	for _, mode := range []string{"load-fail", "paste-fail"} {
		t.Run(mode, func(t *testing.T) {
			h := setupCompactHarness(t)
			out, code := runPasteStdin(t, h, "text", []string{"--stdin", "%7", "buf"}, "TMUX_STUB_MODE="+mode)
			if code != 1 || out != "" {
				t.Errorf("exit %d, output %q; want 1 and no output", code, out)
			}
			if !strings.Contains(h.tmuxCalls(), "delete-buffer -b buf") {
				t.Errorf("expected the buffer to be deleted, got: %s", h.tmuxCalls())
			}
			if strings.Contains(h.tmuxCalls(), "send-keys") {
				t.Errorf("no key may follow a failed paste: %s", h.tmuxCalls())
			}
		})
	}
}

// TestPasteStdin_UsageIsExit2: anything but the exact entry point is refused
// before tmux is touched.
func TestPasteStdin_UsageIsExit2(t *testing.T) {
	for _, args := range [][]string{nil, {"--stdin"}, {"--stdin", "%7"}, {"--stdin", "", "buf"}, {"--stdin", "%7", ""}, {"--paste", "%7", "buf"}, {"--stdin", "%7", "buf", "extra"}} {
		h := setupCompactHarness(t)
		if _, code := runPasteStdin(t, h, "text", args); code != 2 {
			t.Errorf("args %q: exit %d, want 2", args, code)
		}
		if h.tmuxCalls() != "" {
			t.Errorf("args %q: tmux was run: %s", args, h.tmuxCalls())
		}
	}
}
