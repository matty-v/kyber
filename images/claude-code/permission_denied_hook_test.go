package startclaudeshell_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the real hook script with python3. Every payload is
// synthetic: the shape mirrors a Claude Code 2.1.358 PermissionDenied payload
// captured in auto mode, the content is invented.

func runDeniedHook(t *testing.T, log string, stdin []byte) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("the permission-denied hook test requires python3")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", filepath.Join(cwd, "permission-denied-hook.py"))
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "KYBER_PERMISSION_DENIALS_LOG=" + log}
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("hook must exit 0 and print nothing: err=%v out=%q", err, out)
	}
}

func deniedPayload(command, reason string) []byte {
	data, _ := json.Marshal(map[string]any{
		"hook_event_name": "PermissionDenied", "session_id": "11111111-2222-3333-4444-555555555555",
		"cwd": "/home/kyber/work", "permission_mode": "auto", "tool_name": "Bash", "tool_use_id": "toolu_01Synthetic",
		"tool_input": map[string]any{"command": command, "description": "synthetic"}, "reason": reason,
	})
	return data
}

func deniedLines(t *testing.T, log string) []map[string]any {
	t.Helper()
	file, err := os.Open(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var entry map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatalf("line is not JSON: %v: %s", err, scanner.Text())
		}
		lines = append(lines, entry)
	}
	return lines
}

func TestPermissionDeniedHookRecordsOneLinePerBlock(t *testing.T) {
	log := filepath.Join(t.TempDir(), "nested", "denials.jsonl")
	runDeniedHook(t, log, deniedPayload("git push --force origin main", "Force push to a shared branch"))
	runDeniedHook(t, log, deniedPayload("echo second", "second reason"))
	lines := deniedLines(t, log)
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d: %v", len(lines), lines)
	}
	first := lines[0]
	if first["toolName"] != "Bash" || first["reason"] != "Force push to a shared branch" ||
		first["sessionId"] != "11111111-2222-3333-4444-555555555555" ||
		!strings.Contains(first["toolInput"].(string), "git push --force origin main") {
		t.Fatalf("unexpected entry: %v", first)
	}
	if at, ok := first["atMs"].(float64); !ok || at <= 0 {
		t.Fatalf("atMs missing: %v", first)
	}
	info, err := os.Stat(log)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("log mode = %o, want 600", info.Mode().Perm())
	}
}

// Long input is cut, not dropped: the operator still sees which call it was.
func TestPermissionDeniedHookBoundsEachEntry(t *testing.T) {
	log := filepath.Join(t.TempDir(), "denials.jsonl")
	runDeniedHook(t, log, deniedPayload(strings.Repeat("x", 50_000), strings.Repeat("r", 5_000)))
	lines := deniedLines(t, log)
	if len(lines) != 1 {
		t.Fatalf("want 1 line, got %d", len(lines))
	}
	if got := len(lines[0]["toolInput"].(string)); got != 2000 {
		t.Errorf("toolInput length = %d, want 2000", got)
	}
	if got := len(lines[0]["reason"].(string)); got != 1000 {
		t.Errorf("reason length = %d, want 1000", got)
	}
}

// The hook observes only: anything it cannot use is ignored without output,
// and it never fails the harness's hook run.
// A PermissionRequest is an action that needed an approval. Kyber suppresses
// prompts, so it is denied; the hook records it as the other kind and still
// returns no decision, which is what leaves the denial in place.
func TestPermissionDeniedHookRecordsAnApprovalRequestWithoutDeciding(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), ".claude", "kyber-permission-denials.jsonl")
	var payload map[string]any
	if err := json.Unmarshal(deniedPayload("echo needs-approval", ""), &payload); err != nil {
		t.Fatal(err)
	}
	payload["hook_event_name"] = "PermissionRequest"
	delete(payload, "reason")
	raw, _ := json.Marshal(payload)
	// runDeniedHook insists on no output: no decision is returned.
	runDeniedHook(t, logPath, raw)
	lines := deniedLines(t, logPath)
	if len(lines) != 1 {
		t.Fatalf("want one line, got %v", lines)
	}
	entry := lines[0]
	input, _ := entry["toolInput"].(string)
	reason, _ := entry["reason"].(string)
	if entry["kind"] != "approval" || entry["toolName"] != "Bash" || !strings.Contains(input, "needs-approval") ||
		!strings.Contains(reason, "prompts are suppressed") {
		t.Fatalf("unexpected entry: %v", entry)
	}
	// A classifier block is the other kind.
	runDeniedHook(t, logPath, deniedPayload("echo blocked", "synthetic reason"))
	if lines = deniedLines(t, logPath); len(lines) != 2 || lines[1]["kind"] != "classifier" || lines[1]["reason"] != "synthetic reason" {
		t.Fatalf("unexpected lines: %v", lines)
	}
}

func TestPermissionDeniedHookIgnoresWhatItCannotUse(t *testing.T) {
	log := filepath.Join(t.TempDir(), "denials.jsonl")
	other, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash"})
	for _, stdin := range [][]byte{[]byte("not json"), nil, []byte(`["a list"]`), other} {
		runDeniedHook(t, log, stdin)
	}
	if lines := deniedLines(t, log); len(lines) != 0 {
		t.Fatalf("unusable payloads were recorded: %v", lines)
	}
}

func TestPermissionDeniedHookKeepsTheNewestLines(t *testing.T) {
	log := filepath.Join(t.TempDir(), "denials.jsonl")
	var seed strings.Builder
	for i := 0; i < 2000; i++ {
		seed.WriteString(`{"reason":"old"}` + "\n")
	}
	if err := os.WriteFile(log, []byte(seed.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeniedHook(t, log, deniedPayload("echo newest", "newest"))
	lines := deniedLines(t, log)
	if len(lines) != 1000 || lines[len(lines)-1]["reason"] != "newest" {
		t.Fatalf("want 1000 lines ending in the newest, got %d ending %v", len(lines), lines[len(lines)-1])
	}
}
