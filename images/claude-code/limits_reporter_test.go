package startclaudeshell_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// limitsReporterBlock pulls the subscription-limits reporter block out of
// start-claude.sh. The block sits after the script's test short-circuits, so
// running it on its own is the only way to exercise its behaviour rather than
// its text.
func limitsReporterBlock(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("start-claude.sh")
	if err != nil {
		t.Fatal(err)
	}
	const begin = "# ---- BEGIN subscription-limits reporter (MAT-237) ----\n"
	const end = "# ---- END subscription-limits reporter (MAT-237) ----\n"
	i := strings.Index(string(script), begin)
	j := strings.Index(string(script), end)
	if i < 0 || j < i {
		t.Fatal("start-claude.sh has no subscription-limits reporter block")
	}
	return "set -euo pipefail\n" + string(script)[i:j] + "echo boot-continues\n"
}

func TestStartClaudeLimitsReporterBlock(t *testing.T) {
	block := limitsReporterBlock(t)
	tests := []struct {
		name string
		// consent is the KYBER_SUBSCRIPTION_USAGE value; "-" leaves it unset.
		consent     string
		noBinary    bool
		badLogDir   bool
		wantStarted bool
		wantOutput  string
	}{
		{name: "unset means on", consent: "-", wantStarted: true, wantOutput: "limits reporter launched"},
		{name: "on", consent: "on", wantStarted: true, wantOutput: "limits reporter launched"},
		// Opted out at boot: the reporter still starts. It asks before each
		// cycle and must be running to notice an opt-in without a restart.
		{name: "operator opted out still starts", consent: "off", wantStarted: true, wantOutput: "limits reporter launched"},
		{name: "binary missing", consent: "on", noBinary: true, wantOutput: "binary not found"},
		{name: "unwritable log directory falls back to HOME", consent: "on", badLogDir: true, wantStarted: true, wantOutput: "limits reporter launched"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			home := t.TempDir()
			record := filepath.Join(dir, "started")
			stub := filepath.Join(dir, "kyber-claude-limits-reporter")
			if !tc.noBinary {
				// Records its stdin so the test can see it is detached.
				body := "#!/bin/sh\nif read -r line; then echo stdin-open > " + record + "; else echo stdin-eof > " + record + "; fi\necho reporter-log-line\n"
				if err := os.WriteFile(stub, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			logPath := filepath.Join(dir, "logs", "limits.log")
			if tc.badLogDir {
				blocker := filepath.Join(dir, "blocker")
				if err := os.WriteFile(blocker, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				logPath = filepath.Join(blocker, "nested", "limits.log")
			}

			cmd := exec.Command("/bin/bash", "-c", block)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + home,
				"KYBER_LIMITS_REPORTER=" + stub,
				"KYBER_LIMITS_LOG=" + logPath,
			}
			if tc.consent != "-" {
				cmd.Env = append(cmd.Env, "KYBER_SUBSCRIPTION_USAGE="+tc.consent)
			}
			cmd.Stdin = strings.NewReader("the boot script's own stdin\n")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the block must never fail the boot: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.wantOutput) || !strings.Contains(string(out), "boot-continues") {
				t.Fatalf("output = %q, want %q and the boot to continue", out, tc.wantOutput)
			}

			wait := 3 * time.Second
			if !tc.wantStarted {
				wait = 500 * time.Millisecond
			}
			started := waitForNonEmptyFile(record, wait)
			if tc.wantStarted != (started != "") {
				t.Fatalf("reporter started = %v, want %v", started != "", tc.wantStarted)
			}
			if !tc.wantStarted {
				return
			}
			if strings.TrimSpace(started) != "stdin-eof" {
				t.Fatalf("reporter stdin = %q, want it detached from the boot script's stdin", started)
			}
			wantLog := logPath
			if tc.badLogDir {
				wantLog = filepath.Join(home, ".kyber-claude-limits-reporter.log")
			}
			if got := waitForNonEmptyFile(wantLog, 3*time.Second); !strings.Contains(got, "reporter-log-line") {
				t.Fatalf("reporter output not in %s (got %q)", wantLog, got)
			}
		})
	}
}

func waitForNonEmptyFile(path string, timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(25 * time.Millisecond)
	}
	return ""
}

// TestLimitsReporterIsBuiltShippedAndRebuilt guards the three places that must
// agree for the poller to reach an agent: the image builds and copies the
// binary, and build.yml rebuilds the image when the binary or the wire type it
// imports changes.
func TestLimitsReporterIsBuiltShippedAndRebuilt(t *testing.T) {
	dockerfile, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"go build -o /build/kyber-claude-limits-reporter ./cmd/claude-limits-reporter",
		"COPY --from=tokenreporter-builder /build/kyber-claude-limits-reporter /usr/local/bin/kyber-claude-limits-reporter",
	} {
		if !strings.Contains(string(dockerfile), want) {
			t.Errorf("Dockerfile is missing %q", want)
		}
	}

	build, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "build.yml"))
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(build), "            claudeCode:\n")
	if start < 0 {
		t.Fatal("build.yml has no claudeCode path filter")
	}
	filter := string(build)[start:]
	if next := strings.Index(filter, "            codex:\n"); next > 0 {
		filter = filter[:next]
	}
	for _, want := range []string{"'cmd/claude-limits-reporter/**'", "'pkg/subscriptionlimits/**'"} {
		if !strings.Contains(filter, want) {
			t.Errorf("build.yml claudeCode filter does not watch %s: a change would not rebuild the image", want)
		}
	}
}
