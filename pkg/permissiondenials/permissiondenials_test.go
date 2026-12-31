package permissiondenials

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the real reader with python3 against a temporary agent
// home. Every line is synthetic.

// runReader runs Script as the control plane does, with the three roots
// pointed into home, and returns its stdout.
func runReader(t *testing.T, home string, argv ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("the permission-denials reader test requires python3")
	}
	if argv == nil {
		argv = Argv()[1:]
	}
	cmd := exec.Command("python3", argv...)
	cmd.Stdin = strings.NewReader(Script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"),
		"TRANSCRIPT_ROOTFS_ROOT=" + filepath.Join(home, "rootfs", ".claude", "projects"),
		"TRANSCRIPT_OVERLAY_ROOT=" + filepath.Join(home, "overlay", ".claude", "projects"),
		"TRANSCRIPT_BIND_ROOT=" + filepath.Join(home, "bind", ".claude", "projects")}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stderr.Len() != 0 {
		t.Fatalf("reader: err=%v stderr=%q", err, stderr.String())
	}
	return stdout.Bytes()
}

func decode(t *testing.T, out []byte) Document {
	t.Helper()
	var doc Document
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("not a document: %v: %s", err, out)
	}
	if !doc.Valid() {
		t.Fatalf("reader wrote a document Valid refuses: %s", out)
	}
	return doc
}

func writeDenials(t *testing.T, home, root string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, root, ".claude")
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "kyber-permission-denials.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func line(atMs int64, kind, tool, input, reason string) string {
	entry := map[string]any{"atMs": atMs, "sessionId": "s1", "toolName": tool, "toolInput": input, "reason": reason}
	if kind != "" {
		entry["kind"] = kind
	}
	raw, _ := json.Marshal(entry)
	return string(raw)
}

func TestReaderReturnsNewestFirst(t *testing.T) {
	home := t.TempDir()
	writeDenials(t, home, "bind",
		line(1798657970000, "", "Bash", `{"command":"git push --force"}`, "Force push"),
		line(1798657971000, "classifier", "Bash", `{"command":"second"}`, "Second"),
		line(1798657972000, "approval", "Write", `{"file_path":"/etc/x"}`, "Needed an approval"),
	)
	doc := decode(t, runReader(t, home))
	if len(doc.Denials) != 3 || doc.More {
		t.Fatalf("unexpected document: %+v", doc)
	}
	if doc.Denials[0].ToolName != "Write" || doc.Denials[0].Kind != KindApproval || doc.Denials[0].At != "2026-12-30T19:12:52.000Z" {
		t.Fatalf("newest entry: %+v", doc.Denials[0])
	}
	// A line written before the kind existed is a classifier block.
	if last := doc.Denials[2]; last.Kind != KindClassifier || last.Reason != "Force push" || !strings.Contains(last.ToolInput, "git push --force") {
		t.Fatalf("oldest entry: %+v", last)
	}
}

func TestReaderWithNoFileReportsNothing(t *testing.T) {
	doc := decode(t, runReader(t, t.TempDir()))
	if len(doc.Denials) != 0 || doc.More {
		t.Fatalf("unexpected document: %+v", doc)
	}
}

func TestReaderCapsTheListAndSaysThereIsMore(t *testing.T) {
	home := t.TempDir()
	var lines []string
	for i := 0; i < MaxDenials+5; i++ {
		lines = append(lines, line(1798657970000+int64(i), "classifier", "Bash", fmt.Sprintf(`{"n":%d}`, i), "r"))
	}
	writeDenials(t, home, "bind", lines...)
	doc := decode(t, runReader(t, home))
	if len(doc.Denials) != MaxDenials || !doc.More {
		t.Fatalf("got %d entries, more=%v", len(doc.Denials), doc.More)
	}
	if !strings.Contains(doc.Denials[0].ToolInput, fmt.Sprint(MaxDenials+4)) {
		t.Fatalf("newest entry is not the last line: %+v", doc.Denials[0])
	}
}

// Lines the hook cannot have written are skipped; text is bounded and
// characters that can hide or reorder what is displayed are removed.
func TestReaderSkipsBadLinesAndCleansText(t *testing.T) {
	home := t.TempDir()
	writeDenials(t, home, "bind",
		"not json",
		`["a list"]`,
		`{"atMs":"yesterday","toolName":"Bash"}`,
		`{"atMs":1798657970000}`,
		line(1798657971000, "made-up-kind", "Ba\u202esh", strings.Repeat("x", 5000), "ok\u0007 reason"),
	)
	doc := decode(t, runReader(t, home))
	if len(doc.Denials) != 1 {
		t.Fatalf("want 1 usable entry, got %+v", doc.Denials)
	}
	got := doc.Denials[0]
	if got.ToolName != "Bash" || got.Kind != KindClassifier || len(got.ToolInput) != MaxInputRunes || got.Reason != "ok reason" {
		t.Fatalf("unexpected entry: %+v", got)
	}
}

// The file is read only as a regular file in the agent's own .claude
// directory: a link there is not followed.
func TestReaderDoesNotFollowALink(t *testing.T) {
	home := t.TempDir()
	secret := filepath.Join(home, "elsewhere.jsonl")
	if err := os.WriteFile(secret, []byte(line(1798657970000, "classifier", "Bash", "secret", "secret")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "bind", ".claude")
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "kyber-permission-denials.jsonl")); err != nil {
		t.Fatal(err)
	}
	if doc := decode(t, runReader(t, home)); len(doc.Denials) != 0 {
		t.Fatalf("read through a link: %+v", doc.Denials)
	}
}

func TestReaderRefusesOtherArguments(t *testing.T) {
	for _, argv := range [][]string{{"-I", "-B", "-"}, {"-I", "-B", "-", "denials", "extra"}, {"-I", "-B", "-", "list"}} {
		out := runReader(t, t.TempDir(), argv...)
		var failure Failure
		if json.Unmarshal(out, &failure) != nil || failure.Error != ErrInvalidArguments {
			t.Fatalf("argv %v: %s", argv, out)
		}
	}
}

func TestValidRefusesWhatTheReaderCannotWrite(t *testing.T) {
	ok := Denial{At: "2026-12-30T18:32:52.000Z", Kind: KindClassifier, ToolName: "Bash"}
	for name, doc := range map[string]Document{
		"nil list":   {},
		"bad time":   {Denials: []Denial{{At: "yesterday", Kind: KindClassifier, ToolName: "Bash"}}},
		"bad kind":   {Denials: []Denial{{At: ok.At, Kind: "other", ToolName: "Bash"}}},
		"no tool":    {Denials: []Denial{{At: ok.At, Kind: KindClassifier}}},
		"long input": {Denials: []Denial{{At: ok.At, Kind: KindClassifier, ToolName: "Bash", ToolInput: strings.Repeat("x", MaxInputRunes+1)}}},
		"too many":   {Denials: make([]Denial, MaxDenials+1)},
	} {
		if doc.Valid() {
			t.Errorf("%s: Valid accepted it", name)
		}
	}
	if !(Document{Denials: []Denial{ok}}).Valid() || !(Document{Denials: []Denial{}}).Valid() {
		t.Error("Valid refused a good document")
	}
}
