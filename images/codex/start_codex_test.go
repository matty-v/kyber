//go:build integration

// Package startcodexshell invokes start-codex.sh from Go to verify boot-time
// credential handling. The //go:build tag keeps it out of the default
// `go test ./...` run; run with `go test ./images/codex/ -tags=integration`.
package startcodexshell_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// scriptPath returns the absolute path to start-codex.sh.
func scriptPath(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return filepath.Join(wd, "start-codex.sh")
}

// stubBin writes a fake `codex` (and the handful of other binaries the boot
// path shells out to) into a temp dir and returns a PATH with it first.
// `codex login status` must succeed or the script exits 42 before it ever
// reaches the block under test.
func stubBin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	write := func(name, body string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
	}

	// `codex --version` -> a version string; `codex login status` -> success.
	write("codex", `
case "$1" in
  --version) echo "codex-cli 0.146.0" ;;
  login)     exit 0 ;;
  *)         exit 0 ;;
esac`)
	// The boot path reports its version through the sidecar and clones the
	// identity repo; neither is under test here.
	write("curl", `exit 0`)
	write("npm", `exit 0`)
	write("tmux", `exit 0`)

	return dir + ":" + os.Getenv("PATH")
}

func stubDeviceAuthBin(t *testing.T) (path, logPath, donePath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "tmux.log")
	donePath = filepath.Join(dir, "device.done")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("codex", `
if [ "${1:-}" = "--version" ]; then echo "codex-cli 0.146.0"; exit 0; fi
if [ "${1:-}" = "login" ] && [ "${2:-}" = "status" ]; then [ -f "$DEVICE_DONE" ]; exit; fi
exit 0`)
	write("tmux", `
case "${1:-}" in
  new-session)
    printf '%s\n' "$*" >"$DEVICE_LOG"
    printf '%s' '{"auth_mode":"chatgpt","tokens":{"refresh_token":"DEVICE-LOGIN"}}' >"$CODEX_HOME/auth.json"
    touch "$DEVICE_DONE"
    exit 0
    ;;
  has-session) exit 1 ;;
  *) exit 0 ;;
esac`)
	write("curl", `exit 0`)
	write("npm", `exit 0`)
	return dir + ":" + os.Getenv("PATH"), logPath, donePath
}

func stubVersionInstallBin(t *testing.T, initialVersion string) (path, sudoLog, npmLog string) {
	t.Helper()
	dir := t.TempDir()
	versionFile := filepath.Join(dir, "codex.version")
	sudoLog = filepath.Join(dir, "sudo.log")
	npmLog = filepath.Join(dir, "npm.log")
	if err := os.WriteFile(versionFile, []byte(initialVersion), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("codex", `
if [ "${1:-}" = "--version" ]; then echo "codex-cli $(cat "$VERSION_FILE")"; exit 0; fi
if [ "${1:-}" = "login" ] && [ "${2:-}" = "status" ]; then exit 0; fi
exit 0`)
	write("npm", `
printf '%s\n' "$*" >> "$NPM_LOG"
	if [ "${1:-}" = "view" ]; then echo '0.149.0'; fi`)
	write("kyber-harness-install", `
printf '%s\n' "$*" >> "$INSTALLER_LOG"
printf '%s' "$2" > "$VERSION_FILE"`)
	write("sudo", `printf '%s\n' "$*" >> "$SUDO_LOG"; if [ "$1" = /usr/local/bin/kyber-harness-install ]; then shift; exec "$(dirname "$0")/kyber-harness-install" "$@"; fi; exec "$@"`)
	write("curl", `exit 0`)
	write("tmux", `exit 0`)
	return dir + ":" + os.Getenv("PATH"), sudoLog, npmLog
}

func TestStartCodexLatestInstallsOnceAcrossTwoBoots(t *testing.T) {
	path, sudoLog, npmLog := stubVersionInstallBin(t, "0.146.0")
	home := t.TempDir()
	out, err := runBoot(t, home, "", path,
		"KYBER_REQUESTED_CODEX_VERSION=latest",
		"VERSION_FILE="+filepath.Join(strings.Split(path, ":")[0], "codex.version"),
		"SUDO_LOG="+sudoLog,
		"NPM_LOG="+npmLog,
		"INSTALLER_LOG="+npmLog,
		"KYBER_HARNESS_INSTALLER="+filepath.Join(strings.Split(path, ":")[0], "kyber-harness-install"),
	)
	if err != nil {
		t.Fatalf("latest boot failed: %v\n%s", err, out)
	}
	second, err := runBoot(t, home, "", path,
		"KYBER_REQUESTED_CODEX_VERSION=latest",
		"VERSION_FILE="+filepath.Join(strings.Split(path, ":")[0], "codex.version"),
		"SUDO_LOG="+sudoLog,
		"NPM_LOG="+npmLog,
		"INSTALLER_LOG="+npmLog,
		"KYBER_HARNESS_INSTALLER="+filepath.Join(strings.Split(path, ":")[0], "kyber-harness-install"),
	)
	if err != nil {
		t.Fatalf("second latest boot failed: %v\n%s", err, second)
	}
	got, err := os.ReadFile(npmLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(got), "@openai/codex 0.149.0 codex") != 1 {
		t.Fatalf("atomic installer calls = %q, want exactly one across two boots", got)
	}
	if !strings.Contains(string(second), "already installed (0.149.0); skipping install") {
		t.Fatalf("second boot did not skip the resolved latest version:\n%s", second)
	}
	if !strings.Contains(string(out), "runtime version reported: 0.149.0") {
		t.Fatalf("boot did not launch/report installed latest version:\n%s", out)
	}
}

func TestStartCodexBrokenHarnessReportsBeforeAuthentication(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A Node syntax failure may include its own semver. A parsed version is not
	// success unless the harness command itself also exits zero.
	write("codex", `printf 'SyntaxError: invalid token\nNode.js v26.7.0\n' >&2; exit 1`)
	write("curl", `printf '%s\n' "$*" > "$REPORT_FILE"`)
	write("npm", `exit 0`)
	write("tmux", `exit 99`)
	out, err := runBoot(t, t.TempDir(), "", dir+":"+os.Getenv("PATH"), "REPORT_FILE="+report)
	if err == nil || !strings.Contains(err.Error(), "exit status 43") {
		t.Fatalf("broken harness exit = %v\n%s", err, out)
	}
	body, readErr := os.ReadFile(report)
	if readErr != nil || !strings.Contains(string(body), `"usable":false`) || !strings.Contains(string(body), `"runtime":"codex"`) {
		t.Fatalf("runtime failure report = %q, err=%v", body, readErr)
	}
	if !strings.Contains(string(body), `Node.js v26.7.0`) {
		t.Fatalf("runtime failure report lost nonzero semver output: %q", body)
	}
	if strings.Contains(string(out), "device authorization") {
		t.Fatalf("authentication ran after failed runtime probe:\n%s", out)
	}
}

// runBoot invokes start-codex.sh with SKIP_CODEX_LAUNCH so it stops after the
// boot path completes.
func runBoot(t *testing.T, home, authJSON, path string, extraEnv ...string) ([]byte, error) {
	t.Helper()
	persistRoot := t.TempDir()
	installer := filepath.Join(persistRoot, "test-installer")
	if err := os.WriteFile(installer, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", scriptPath(t))
	env := []string{
		"HOME=" + home,
		"CODEX_HOME=" + filepath.Join(home, ".codex"),
		"KYBER_PERSIST_ROOT=" + persistRoot,
		"KYBER_HARNESS_INSTALLER=" + installer,
		"PATH=" + path,
		"SKIP_CODEX_LAUNCH=1",
		"AGENT_NAME=unit-test",
		// Every path this script writes MUST be redirected into the test's
		// temp dirs. The managed config was the one that was not: it defaults
		// to the real /etc/codex/managed_config.toml, so running this suite
		// wrote a root-owned directory onto whatever machine ran it. On an
		// agent pod, where the root filesystem is persistent, that outlived
		// every restart and locked codex out of its own configuration — it is
		// how k-2so broke. Set centrally so no test can inherit the default
		// by omission; extraEnv still wins for tests that override it.
		"KYBER_MANAGED_CODEX_CONFIG=" + filepath.Join(persistRoot, "etc", "codex", "managed_config.toml"),
	}
	if authJSON != "" {
		env = append(env, "CODEX_AUTH_JSON="+authJSON)
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	return cmd.CombinedOutput()
}

func TestStartCodexRunsDeviceAuthWhenSubscriptionLoginMissing(t *testing.T) {
	path, logPath, donePath := stubDeviceAuthBin(t)
	out, err := runBoot(t, t.TempDir(), `{}`, path,
		"DEVICE_LOG="+logPath, "DEVICE_DONE="+donePath)
	if err != nil {
		t.Fatalf("device-auth boot failed: %v\n%s", err, out)
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBytes), "codex login --device-auth") {
		t.Fatalf("tmux command = %q, want codex login --device-auth", logBytes)
	}
	if !strings.Contains(string(out), "device authorization completed") {
		t.Fatalf("boot output does not report completed device auth:\n%s", out)
	}
}

func TestStartCodexMarkerRunsDeviceAuthEvenWhenCLIStatusSucceeds(t *testing.T) {
	path, logPath, donePath := stubDeviceAuthBin(t)
	// Codex 0.146 reports success for `login status` when auth.json is `{}`.
	// Simulate that behavior before boot; Kyber's marker must still win.
	if err := os.WriteFile(donePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, t.TempDir(), `{}`, path,
		"DEVICE_LOG="+logPath, "DEVICE_DONE="+donePath)
	if err != nil {
		t.Fatalf("device-auth boot failed: %v\n%s", err, out)
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBytes), "codex login --device-auth") {
		t.Fatalf("tmux command = %q, want marker to force codex login --device-auth", logBytes)
	}
}

func TestStartCodexRejectsUnreplacedDeviceMarker(t *testing.T) {
	path, _, donePath := stubDeviceAuthBin(t)
	if err := os.WriteFile(donePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Do not use the tmux stub's new-session path, which simulates a completed
	// login by replacing auth.json. This stub ends the auth session immediately
	// while leaving Kyber's marker in place; `codex login status` still succeeds.
	stubDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stubDir, "tmux"), []byte(`#!/usr/bin/env bash
case "${1:-}" in
  new-session) exit 0 ;;
  has-session) exit 1 ;;
  *) exit 0 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, t.TempDir(), `{}`, stubDir+":"+path)
	if err == nil {
		t.Fatalf("boot accepted an unreplaced device marker:\n%s", out)
	}
	if !strings.Contains(string(out), "device authorization did not complete") {
		t.Fatalf("unexpected failure output:\n%s", out)
	}
}

func TestStartCodexAPIKeySkipsSubscriptionLogin(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("failure=", fail), func(t *testing.T) {
			home := t.TempDir()
			path := stubBin(t)
			bin := t.TempDir()
			marker := filepath.Join(home, "api-login")
			stub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
if [ "$1" = login ] && [ "${2:-}" = --with-api-key ]; then
  [ "$#" = 2 ] || exit 81
  key="$(cat)"
  [ "$key" = 'fixture-openai-api-key' ] || exit 82
  [ -z "${CODEX_AUTH_JSON:-}" ] || exit 83
  [ "${FAIL_LOGIN:-0}" = 0 ] || exit 84
  printf configured > "$LOGIN_MARKER"
  printf '{}' > "$CODEX_HOME/auth.json"
  exit 0
fi
exit 85
`
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(stub), 0755); err != nil {
				t.Fatal(err)
			}
			flag := "0"
			if fail {
				flag = "1"
			}
			out, err := runBoot(t, home, `{"tokens":{"refresh_token":"alternate-mode"}}`, bin+":"+path, "OPENAI_API_KEY=fixture-openai-api-key", "LOGIN_MARKER="+marker, "FAIL_LOGIN="+flag)
			if fail {
				if err == nil || !strings.Contains(string(out), "API-key login setup failed") {
					t.Fatalf("failed login accepted: %v: %s", err, out)
				}
			} else {
				if err != nil {
					t.Fatalf("API-key boot failed: %v: %s", err, out)
				}
				if _, err := os.Stat(marker); err != nil {
					t.Fatal("native API-key login not called")
				}
				info, err := os.Stat(filepath.Join(home, ".codex", "auth.json"))
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("native credentials must be private")
				}
			}
			if strings.Contains(string(out), "device authorization") || strings.Contains(string(out), "fixture-openai-api-key") {
				t.Fatal("auth mode fallback or credential logging")
			}
		})
	}
}

func TestStartCodexInstallsTelegramSkillOnlyWhenEnabled(t *testing.T) {
	skillRoot := t.TempDir()
	skillDir := filepath.Join(skillRoot, "telegram-messaging")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: telegram-messaging\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	out, err := runBoot(t, home, secretCred, stubBin(t),
		"KYBER_TELEGRAM_MCP_URL=http://127.0.0.1:14006/mcp", "KYBER_PLATFORM_SKILLS_DIR="+skillRoot)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	installed := filepath.Join(home, ".codex", "skills", "telegram-messaging", "SKILL.md")
	if _, err := os.Stat(installed); err != nil {
		t.Fatalf("Telegram skill was not installed: %v\n%s", err, out)
	}

	disabledHome := t.TempDir()
	if out, err := runBoot(t, disabledHome, secretCred, stubBin(t), "KYBER_PLATFORM_SKILLS_DIR="+skillRoot); err != nil {
		t.Fatalf("disabled boot failed: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(disabledHome, ".codex", "skills", "telegram-messaging")); !os.IsNotExist(err) {
		t.Fatalf("Telegram skill installed without Telegram enabled: %v", err)
	}
}

func TestStartCodexInstallsDiscordSkillOnlyWhenEnabled(t *testing.T) {
	skillRoot := t.TempDir()
	skillDir := filepath.Join(skillRoot, "discord-messaging")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: discord-messaging\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	out, err := runBoot(t, home, secretCred, stubBin(t),
		"KYBER_DISCORD_MCP_URL=http://127.0.0.1:14007/mcp", "KYBER_PLATFORM_SKILLS_DIR="+skillRoot)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	installed := filepath.Join(home, ".codex", "skills", "discord-messaging", "SKILL.md")
	if _, err := os.Stat(installed); err != nil {
		t.Fatalf("Discord skill was not installed: %v\n%s", err, out)
	}

	disabledHome := t.TempDir()
	if out, err := runBoot(t, disabledHome, secretCred, stubBin(t), "KYBER_PLATFORM_SKILLS_DIR="+skillRoot); err != nil {
		t.Fatalf("disabled boot failed: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(disabledHome, ".codex", "skills", "discord-messaging")); !os.IsNotExist(err) {
		t.Fatalf("Discord skill installed without Discord enabled: %v", err)
	}
}

func readAuth(t *testing.T, home string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".codex", "auth.json"))
	if err != nil {
		t.Fatalf("read auth.json: %v", err)
	}
	return string(data)
}

func TestStartCodexDisablesRuntimeSelfUpdatePrompt(t *testing.T) {
	home := t.TempDir()
	managed := filepath.Join(t.TempDir(), "managed_config.toml")
	out, err := runBoot(t, home, secretCred, stubBin(t), "KYBER_MANAGED_CODEX_CONFIG="+managed)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	// Kyber's settings moved out of the agent-owned config.toml and into the
	// system managed config, so that rewriting them cannot clobber MCP
	// servers the agent registered itself.
	config, err := os.ReadFile(managed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), "check_for_update_on_startup = false") {
		t.Fatalf("managed config does not disable Codex's self-update prompt:\n%s", config)
	}
}

func TestStartCodexRegistersDiscordMCP(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	// Registration goes through `codex mcp add`, which edits config.toml as
	// TOML. The old heredoc append is deliberately gone: it only worked
	// because the boot path truncated the file first.
	for _, want := range []string{"kyber_converge_mcp kyber_discord", `"${KYBER_DISCORD_MCP_URL:-}"`} {
		if !strings.Contains(string(script), want) {
			t.Fatalf("start-codex.sh missing Discord MCP registration %q", want)
		}
	}
	if strings.Contains(string(script), `cat > "$CODEX_HOME/config.toml"`) {
		t.Fatal("start-codex.sh still truncates the agent's config.toml")
	}
}

func TestStartCodexRegistersSlackMCP(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kyber_converge_mcp kyber_slack", `"${KYBER_SLACK_MCP_URL:-}"`} {
		if !strings.Contains(string(script), want) {
			t.Fatalf("start-codex.sh missing Slack MCP registration %q", want)
		}
	}
}

func TestStartCodexRegistersRequestReplyMCP(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kyber_converge_mcp kyber_request_reply", `"${KYBER_REQUEST_MCP_URL:-}"`} {
		if !strings.Contains(string(script), want) {
			t.Fatalf("start-codex.sh missing request MCP registration %q", want)
		}
	}
}

func TestStartCodexRegistersA2AMCP(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kyber_converge_mcp kyber_a2a", `"${KYBER_A2A_MCP_URL:-}"`} {
		if !strings.Contains(string(script), want) {
			t.Fatalf("start-codex.sh missing A2A MCP registration %q", want)
		}
	}
}

func TestStartCodexRendersSessionRecall(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "dev", "echo-agent")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "session-state.json")
	const snapshot = `{"updated_at":"2026-08-06T14:00:03Z","last_activity":"Saved the launch plan.","recent_exchanges":[{"role":"user","timestamp":"2026-08-06T14:00:01Z","content":"Remember the plan"},{"role":"assistant","timestamp":"2026-08-06T14:00:03Z","content":"Saved the launch plan."}]}`
	if err := os.WriteFile(state, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, home, secretCred, stubBin(t),
		"KYBER_IDENTITY_REPO=matty-v/echo-agent", "KYBER_SESSION_STATE_FILE="+state,
		"KYBER_IDENTITY_REPO_SCRIPT=/dev/null")
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	recall, err := os.ReadFile(filepath.Join(repo, ".runtime", "session-recall.md"))
	if err != nil {
		t.Fatalf("session-recall.md not written: %v\n%s", err, out)
	}
	for _, want := range []string{"Saved the launch plan.", "Remember the plan", "2026-08-06T14:00:03Z"} {
		if !strings.Contains(string(recall), want) {
			t.Errorf("session recall missing %q:\n%s", want, recall)
		}
	}
}

func TestRestartSessionDoesNotLeakSessionLockIntoTmux(t *testing.T) {
	script, err := os.ReadFile("start-codex.sh")
	if err != nil {
		t.Fatal(err)
	}
	const want = `"\${TMUX[@]}" new-session -d -s agent -c $(printf '%q' "$LAUNCH_DIR") "\$RELAUNCH_CMD" 9>&-`
	if !strings.Contains(string(script), want) {
		t.Fatal("restart-session tmux launch does not close fd 9; tmux would inherit the session lock and permanently block inbound dispatch")
	}
}

// TestStartCodexSessionResumeSourceContract pins the kyber#118 source
// invariants that the rendered-script test below cannot see: the resume
// command is captured AFTER the startup prompt joins CODEX_ARGS (a resumed
// session receives the prompt as its wake-up turn, so an agent interrupted
// mid-task continues instead of idling), and boot gates on the enable flag
// plus a recorded session.
func TestStartCodexSessionResumeSourceContract(t *testing.T) {
	src, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	resumeDef := strings.Index(s, `CODEX_RESUME_CMD="codex resume --last $(printf '%q ' "${CODEX_ARGS[@]}")"`)
	promptAppend := strings.Index(s, `CODEX_ARGS+=(-- "$KYBER_STARTUP_PROMPT")`)
	if resumeDef < 0 {
		t.Fatal("CODEX_RESUME_CMD definition missing")
	}
	if promptAppend < 0 {
		t.Fatal("startup prompt append missing")
	}
	if resumeDef < promptAppend {
		t.Fatal("CODEX_RESUME_CMD is built BEFORE the startup prompt joins CODEX_ARGS — a resumed session would idle with no turn to act on")
	}
	if !strings.Contains(s, `BOOT_LAUNCH_CMD="$CODEX_RESUME_CMD"`) {
		t.Fatal("boot launch never selects the resume command")
	}
	if !strings.Contains(s, `"$PERSIST_ROOT/last-codex-launch.sh" $RELAUNCH_FLAG || true`) {
		t.Fatal("crash watchdog lost the --fresh fallback for poison transcripts")
	}
}

// TestGeneratedCodexRelaunchScript_SessionResume renders the last-codex-launch.sh
// heredoc exactly as boot would (resume enabled) and executes the result in
// all three modes, asserting against a logging tmux stub:
//
//	bare + empty session store  -> fresh launch (with startup prompt)
//	bare + recorded session     -> `codex resume --last` (prompt delivered
//	                               into the resumed session)
//	--fresh + recorded session  -> fresh launch (intentional restart wins)
func TestGeneratedCodexRelaunchScript_SessionResume(t *testing.T) {
	src, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(src), "\n")
	start, end := -1, -1
	for i, l := range lines {
		if strings.HasPrefix(l, `cat > "$PERSIST_ROOT/last-codex-launch.sh" <<EOF`) {
			start = i
		} else if start >= 0 && l == "EOF" {
			end = i
			break
		}
	}
	if start < 0 || end < 0 {
		t.Fatalf("could not locate last-codex-launch.sh heredoc (start=%d end=%d)", start, end)
	}
	block := strings.Join(lines[start:end+1], "\n")

	work := t.TempDir()
	persist := filepath.Join(work, "persist")
	if err := os.MkdirAll(filepath.Join(persist, "var", "lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(work, "codex-home")
	sessionDay := filepath.Join(codexHome, "sessions", "2026", "08", "23")
	if err := os.MkdirAll(sessionDay, 0o755); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(work, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// has-session answers from a flag file (absent = dead session, the
	// normal watchdog case); everything else is logged.
	tmuxLog := filepath.Join(work, "tmux.log")
	aliveFlag := filepath.Join(work, "session-alive")
	if err := os.WriteFile(filepath.Join(bin, "tmux"),
		[]byte("#!/usr/bin/env bash\ncase \"$*\" in *has-session*) [ -f '"+aliveFlag+"' ] && exit 0 || exit 1;; esac\necho \"tmux $*\" >> '"+tmuxLog+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	wrapper := strings.Join([]string{
		"set -u",
		"PERSIST_ROOT='" + persist + "'",
		"LAUNCH_DIR='/home/kyber/dev/test-agent'",
		"CODEX_HOME='" + codexHome + "'",
		`CODEX_LAUNCH_CMD='codex --model gpt-test --ask-for-approval never --sandbox danger-full-access -- startup\ prompt'`,
		`CODEX_RESUME_CMD='codex resume --last --model gpt-test --ask-for-approval never --sandbox danger-full-access -- startup\ prompt'`,
		"SESSION_RESUME_ENABLED=1",
		block,
		"",
	}, "\n")
	wrapperPath := filepath.Join(work, "wrapper.sh")
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/bash", wrapperPath).CombinedOutput(); err != nil {
		t.Fatalf("rendering heredoc: %v\n%s", err, out)
	}
	gen := filepath.Join(persist, "last-codex-launch.sh")

	run := func(arg ...string) string {
		t.Helper()
		os.Remove(tmuxLog)
		cmd := exec.Command("/bin/bash", append([]string{gen}, arg...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("running generated script %v: %v\n%s", arg, err, out)
		}
		log, err := os.ReadFile(tmuxLog)
		if err != nil {
			t.Fatalf("tmux stub never ran: %v", err)
		}
		return string(log)
	}

	if got := run(); !strings.Contains(got, "codex --model gpt-test") || strings.Contains(got, "resume --last") {
		t.Errorf("empty store: want fresh launch, got:\n%s", got)
	}

	if err := os.WriteFile(filepath.Join(sessionDay, "rollout-1.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := run(); !strings.Contains(got, "codex resume --last") {
		t.Errorf("recorded session: want resume launch, got:\n%s", got)
	} else if !strings.Contains(got, "startup") {
		t.Errorf("resume launch must deliver the startup prompt, got:\n%s", got)
	}

	if got := run("--fresh"); strings.Contains(got, "resume --last") {
		t.Errorf("--fresh: intentional restart must stay fresh, got:\n%s", got)
	}

	// Race guard: a bare (watchdog) invocation that finds the session alive
	// must do nothing; --fresh still kills + relaunches.
	if err := os.WriteFile(aliveFlag, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	os.Remove(tmuxLog)
	cmd := exec.Command("/bin/bash", gen)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bare run with live session: %v\n%s", err, out)
	} else if !strings.Contains(string(out), "already alive") {
		t.Errorf("bare run with live session did not report the race skip:\n%s", out)
	}
	if _, err := os.Stat(tmuxLog); err == nil {
		log, _ := os.ReadFile(tmuxLog)
		t.Errorf("bare run with live session must not kill/relaunch, but ran:\n%s", log)
	}
	if got := run("--fresh"); !strings.Contains(got, "new-session") {
		t.Errorf("--fresh with live session must still relaunch, got:\n%s", got)
	}
}

const (
	secretCred = `{"auth_mode":"chatgpt","tokens":{"refresh_token":"SECRET-ORIGINAL"},"last_refresh":"2026-07-25T20:18:23Z"}`
	// What the CLI would leave behind after a successful refresh: a NEW
	// refresh token, because ChatGPT rotates them on every use.
	refreshedCred = `{"auth_mode":"chatgpt","tokens":{"refresh_token":"ROTATED-BY-CLI"},"last_refresh":"2026-08-04T20:18:23Z"}`
	reauthCred    = `{"auth_mode":"chatgpt","tokens":{"refresh_token":"OPERATOR-REAUTH"},"last_refresh":"2026-08-05T09:00:00Z"}`
)

// TestStartCodex_FirstBoot_SeedsFromSecret covers the cold path: nothing on
// disk, so the Secret's copy must be installed.
func TestStartCodex_FirstBoot_SeedsFromSecret(t *testing.T) {
	home := t.TempDir()
	path := stubBin(t)

	out, err := runBoot(t, home, secretCred, path)
	if err != nil {
		t.Fatalf("boot failed: %v\noutput:\n%s", err, out)
	}
	if got := readAuth(t, home); got != secretCred {
		t.Fatalf("auth.json = %s, want the secret copy %s", got, secretCred)
	}
	if !strings.Contains(string(out), "no local copy") {
		t.Errorf("expected the no-local-copy seed message, got:\n%s", out)
	}
}

// TestStartCodex_Reboot_KeepsRefreshedCredential is the regression test for
// kyber#681 and the whole point of the fix.
//
// Before the fix this block overwrote auth.json unconditionally, so the token
// the CLI had rotated into place was replaced by the Secret's already-burnt
// original. Because ChatGPT refresh tokens are single use, that made the agent
// permanently unauthenticated — HK-47's failure mode on 2026-08-04.
func TestStartCodex_Reboot_KeepsRefreshedCredential(t *testing.T) {
	home := t.TempDir()
	path := stubBin(t)

	// Boot 1: seed from the Secret.
	if out, err := runBoot(t, home, secretCred, path); err != nil {
		t.Fatalf("first boot failed: %v\noutput:\n%s", err, out)
	}

	// The CLI refreshes during the session and rotates the refresh token.
	authPath := filepath.Join(home, ".codex", "auth.json")
	if err := os.WriteFile(authPath, []byte(refreshedCred), 0o600); err != nil {
		t.Fatalf("simulate refresh: %v", err)
	}

	// Boot 2: the Secret still holds the ORIGINAL, now-burnt credential.
	out, err := runBoot(t, home, secretCred, path)
	if err != nil {
		t.Fatalf("second boot failed: %v\noutput:\n%s", err, out)
	}

	got := readAuth(t, home)
	if got == secretCred {
		t.Fatal("REGRESSION (kyber#681): boot clobbered the CLI-refreshed credential " +
			"with the Secret's burnt original — the agent can never authenticate again")
	}
	if got != refreshedCred {
		t.Fatalf("auth.json = %s, want the refreshed copy %s", got, refreshedCred)
	}
	if !strings.Contains(string(out), "keeping locally refreshed") {
		t.Errorf("expected the keep-local message, got:\n%s", out)
	}
}

// TestStartCodex_SecretChanged_OperatorReauthWins guards the other direction:
// seed-if-changed must not become never-seed-again. Re-authorising from the PWA
// updates the Secret, and that has to reach the pod even though a (dead) local
// copy exists.
func TestStartCodex_SecretChanged_OperatorReauthWins(t *testing.T) {
	home := t.TempDir()
	path := stubBin(t)

	if out, err := runBoot(t, home, secretCred, path); err != nil {
		t.Fatalf("first boot failed: %v\noutput:\n%s", err, out)
	}
	authPath := filepath.Join(home, ".codex", "auth.json")
	if err := os.WriteFile(authPath, []byte(refreshedCred), 0o600); err != nil {
		t.Fatalf("simulate refresh: %v", err)
	}

	// Operator re-authorises: the Secret now carries a brand new document.
	out, err := runBoot(t, home, reauthCred, path)
	if err != nil {
		t.Fatalf("reauth boot failed: %v\noutput:\n%s", err, out)
	}
	if got := readAuth(t, home); got != reauthCred {
		t.Fatalf("auth.json = %s, want the operator's new credential %s", got, reauthCred)
	}
	if !strings.Contains(string(out), "secret changed") {
		t.Errorf("expected the secret-changed seed message, got:\n%s", out)
	}
}

// TestStartCodex_UpgradeAdoptsExistingCredential covers the migration boot: an
// agent created before this fix has a live auth.json but no seed marker.
//
// Seeding there would clobber a possibly-already-refreshed credential exactly
// once, on the upgrade boot — which for a HEALTHY Codex agent means burning a
// working login. The upgrade must adopt what is on disk, not overwrite it.
func TestStartCodex_UpgradeAdoptsExistingCredential(t *testing.T) {
	home := t.TempDir()
	path := stubBin(t)

	// Simulate the pre-fix world: a refreshed credential on disk, no marker.
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(refreshedCred), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	out, err := runBoot(t, home, secretCred, path)
	if err != nil {
		t.Fatalf("upgrade boot failed: %v\noutput:\n%s", err, out)
	}
	if got := readAuth(t, home); got != refreshedCred {
		t.Fatalf("upgrade boot clobbered a live credential: auth.json = %s, want %s", got, refreshedCred)
	}
	if !strings.Contains(string(out), "adopted existing") {
		t.Errorf("expected the adoption message, got:\n%s", out)
	}

	// And the marker it wrote must make the NEXT operator re-auth still win.
	out, err = runBoot(t, home, reauthCred, path)
	if err != nil {
		t.Fatalf("post-adoption reauth boot failed: %v\noutput:\n%s", err, out)
	}
	if got := readAuth(t, home); got != reauthCred {
		t.Fatalf("re-auth after adoption did not take: auth.json = %s, want %s", got, reauthCred)
	}
}

// TestStartCodex_EmptyLocalFile_Reseeds covers a truncated auth.json — a
// zero-byte file must not be mistaken for a valid local credential.
func TestStartCodex_EmptyLocalFile_Reseeds(t *testing.T) {
	home := t.TempDir()
	path := stubBin(t)

	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), nil, 0o600); err != nil {
		t.Fatalf("write empty: %v", err)
	}

	if out, err := runBoot(t, home, secretCred, path); err != nil {
		t.Fatalf("boot failed: %v\noutput:\n%s", err, out)
	}
	if got := readAuth(t, home); got != secretCred {
		t.Fatalf("auth.json = %s, want the secret copy %s", got, secretCred)
	}
}

func TestStartCodex_StartupPromptIsSingleQuotedArgument(t *testing.T) {
	src, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, `CODEX_ARGS+=(-- "$KYBER_STARTUP_PROMPT")`) {
		t.Fatal("startup prompt is not appended as one argument after --")
	}
	if !strings.Contains(s, `CODEX_LAUNCH_CMD="codex $(printf '%q ' "${CODEX_ARGS[@]}")"`) {
		t.Fatal("Codex launch command no longer shell-quotes its argument array")
	}
}

// stubMCPBin writes a `codex` stub that actually implements the `mcp`
// subcommands against $CODEX_HOME/config.toml, so a test can assert what the
// boot path does to a real file rather than only that it shelled out.
// Mirrors the parts of `codex mcp` the boot path relies on: `add` upserts,
// `remove` is a no-op when the entry is absent, and `list` fails when the
// file does not parse.
func stubMCPBin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
	}
	write("codex", `
cfg="$CODEX_HOME/config.toml"
strip_block() { # $1 = server name
  [ -f "$cfg" ] || return 0
  awk -v name="[mcp_servers.$1]" '
    $0 == name { skip = 1; next }
    /^\[/      { skip = 0 }
    !skip      { print }
  ' "$cfg" > "$cfg.tmp" && mv "$cfg.tmp" "$cfg"
}
case "${1:-}" in
  --version) echo "codex-cli 0.150.1" ;;
  login)     exit 0 ;;
  mcp)
    case "${2:-}" in
      list)   grep -q UNPARSEABLE "$cfg" 2>/dev/null && exit 1; exit 0 ;;
      add)    name="$3"; url=""
              shift 3
              while [ $# -gt 0 ]; do
                if [ "$1" = "--url" ]; then url="$2"; fi
                shift
              done
              strip_block "$name"
              printf '\n[mcp_servers.%s]\nurl = "%s"\n' "$name" "$url" >> "$cfg" ;;
      remove) strip_block "$3" ;;
      *)      exit 0 ;;
    esac ;;
  *) exit 0 ;;
esac`)
	write("curl", `exit 0`)
	write("npm", `exit 0`)
	write("tmux", `exit 0`)
	write("sudo", `exec "$@"`)
	return dir + ":" + os.Getenv("PATH")
}

// seedCodexConfig writes a config.toml containing an agent-registered MCP
// server plus an unrelated top-level key, and returns the managed-config path
// the boot run should use.
func seedCodexConfig(t *testing.T, home, body string) string {
	t.Helper()
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(t.TempDir(), "managed_config.toml")
}

const agentOwnedConfig = `some_agent_setting = 42

[mcp_servers.atlassian_rovo]
command = "npx"
args = ["-y", "mcp-remote", "https://example.atlassian.net/mcp"]
`

// A custom MCP server registered by the agent must survive a boot. Before
// kyber#MCPFIX the boot path truncated config.toml with `cat >`, so the entry
// was deleted on every restart and no durable integration was possible.
func TestStartCodexPreservesAgentAddedMCPServers(t *testing.T) {
	home := t.TempDir()
	managed := seedCodexConfig(t, home, agentOwnedConfig)

	out, err := runBoot(t, home, secretCred, stubMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"KYBER_TELEGRAM_MCP_URL=http://127.0.0.1:14004/mcp",
		"KYBER_DISCORD_MCP_URL=http://127.0.0.1:14005/mcp")
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(config)
	for _, want := range []string{
		"[mcp_servers.atlassian_rovo]", // the agent's own entry
		`args = ["-y", "mcp-remote", "https://example.atlassian.net/mcp"]`,
		"some_agent_setting = 42",      // unrelated key
		"[mcp_servers.kyber_telegram]", // managed entries still converge
		"[mcp_servers.kyber_discord]",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("config.toml lost %q after boot:\n%s", want, got)
		}
	}
}

// Kyber's own settings must not land in the agent's file at all.
func TestStartCodexKeepsItsOwnSettingsOutOfAgentConfig(t *testing.T) {
	home := t.TempDir()
	managed := seedCodexConfig(t, home, agentOwnedConfig)

	out, err := runBoot(t, home, secretCred, stubMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"approval_policy", "sandbox_mode", "check_for_update_on_startup", "trust_level"} {
		if strings.Contains(string(config), unwanted) {
			t.Fatalf("Kyber setting %q written into the agent's config.toml:\n%s", unwanted, config)
		}
	}

	managedBody, err := os.ReadFile(managed)
	if err != nil {
		t.Fatalf("managed config not written: %v", err)
	}
	for _, want := range []string{
		`approval_policy = "never"`,
		`sandbox_mode = "danger-full-access"`,
		"check_for_update_on_startup = false",
		`tui.resume_cwd = "current"`,
		`trust_level = "trusted"`,
	} {
		if !strings.Contains(string(managedBody), want) {
			t.Fatalf("managed config missing %q:\n%s", want, managedBody)
		}
	}
}

// A managed channel that gets disabled must not leave a stale entry behind.
func TestStartCodexRemovesDisabledManagedMCP(t *testing.T) {
	home := t.TempDir()
	managed := seedCodexConfig(t, home, agentOwnedConfig+`
[mcp_servers.kyber_discord]
url = "http://127.0.0.1:14005/mcp"
`)

	out, err := runBoot(t, home, secretCred, stubMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"KYBER_TELEGRAM_MCP_URL=http://127.0.0.1:14004/mcp")
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(config)
	if strings.Contains(got, "[mcp_servers.kyber_discord]") {
		t.Fatalf("disabled Discord MCP left a stale entry:\n%s", got)
	}
	if !strings.Contains(got, "[mcp_servers.kyber_telegram]") {
		t.Fatalf("enabled Telegram MCP not registered:\n%s", got)
	}
	if !strings.Contains(got, "[mcp_servers.atlassian_rovo]") {
		t.Fatalf("agent's own MCP entry lost:\n%s", got)
	}
}

// An unparseable config.toml must be recovered, not fatal — the same
// treatment start-claude.sh gives a corrupt ~/.claude.json.
func TestStartCodexRecoversUnparseableConfig(t *testing.T) {
	home := t.TempDir()
	managed := seedCodexConfig(t, home, "UNPARSEABLE ((( not toml\n")

	out, err := runBoot(t, home, secretCred, stubMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"KYBER_TELEGRAM_MCP_URL=http://127.0.0.1:14004/mcp")
	if err != nil {
		t.Fatalf("boot failed on a corrupt config: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml.corrupt")); err != nil {
		t.Fatalf("corrupt config was not preserved for diagnosis: %v", err)
	}
	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "UNPARSEABLE") {
		t.Fatalf("corrupt config.toml was not reset:\n%s", config)
	}
	if !strings.Contains(string(config), "[mcp_servers.kyber_telegram]") {
		t.Fatalf("managed MCP not registered after recovery:\n%s", config)
	}
}

// stubBrokenMCPBin writes a `codex` whose `mcp list` always fails, standing in
// for a fault that is NOT the agent's config.toml — a malformed managed
// setting, an I/O error, or a broken codex binary. The boot path must not read
// that as "the user's file is corrupt".
func stubBrokenMCPBin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
	}
	write("codex", `
case "${1:-}" in
  --version) echo "codex-cli 0.150.1" ;;
  login)     exit 0 ;;
  mcp)       exit 1 ;;
  *)         exit 0 ;;
esac`)
	write("curl", `exit 0`)
	write("npm", `exit 0`)
	write("tmux", `exit 0`)
	write("sudo", `exec "$@"`)
	return dir + ":" + os.Getenv("PATH")
}

// A `codex mcp` failure that is not attributable to the agent's config.toml
// must leave that file completely alone. Resetting it here would destroy every
// custom MCP server and unrelated setting — the data loss this change exists
// to prevent — so the boot path probes an empty config first and only treats
// the file as corrupt when the empty one parses and this one does not.
func TestStartCodexKeepsUserConfigWhenFailureIsNotTheUserFile(t *testing.T) {
	home := t.TempDir()
	managed := seedCodexConfig(t, home, agentOwnedConfig)

	out, err := runBoot(t, home, secretCred, stubBrokenMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"KYBER_TELEGRAM_MCP_URL=http://127.0.0.1:14004/mcp")
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(config) != agentOwnedConfig {
		t.Fatalf("agent config.toml was modified despite the failure not being its fault:\ngot:\n%s\nwant:\n%s", config, agentOwnedConfig)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml.corrupt")); err == nil {
		t.Fatal("a valid config.toml was backed up and reset as if it were corrupt")
	}
	if !strings.Contains(string(out), "skipping MCP convergence") {
		t.Fatalf("boot output does not report that convergence was skipped:\n%s", out)
	}
}

// ---- Scheduled-job turn-boundary hooks (FAL-8) -------------------------------
//
// Codex 0.146.0 exposes the same two hook events Claude Code uses
// (UserPromptSubmit, Stop). They are registered in the Kyber-managed config
// rather than the agent's own, because hooks in the agent's config sit behind
// an interactive trust prompt that a headless pod can never answer. These
// cover the three cases the contract turns on: both signals registered, only
// one registered, and neither available.

// cronHookEnv points the boot path at temp paths the test can inspect.
// turnStartExists/postrunExists control which of the two hook commands is
// actually installed, which is what drives the both-or-neither rule. Disable
// the unrelated goal hook so the result is independent of the host PATH.
func cronHookEnv(t *testing.T, turnStartExists, postrunExists bool) (sentinel, managed string, env []string) {
	t.Helper()
	dir := t.TempDir()
	sentinel = filepath.Join(dir, "run", "kyber-cron-postrun-enabled")
	managed = filepath.Join(dir, "etc", "managed_config.toml")

	postrun := filepath.Join(dir, "kyber-cron-postrun")
	turnstart := filepath.Join(dir, "kyber-cron-turn-start")
	install := func(p string) {
		if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	if turnStartExists {
		install(turnstart)
	}
	if postrunExists {
		install(postrun)
	}

	return sentinel, managed, []string{
		"KYBER_CRON_POSTRUN_SENTINEL=" + sentinel,
		"KYBER_MANAGED_CODEX_CONFIG=" + managed,
		"KYBER_CRON_POSTRUN_CMD=" + postrun,
		"KYBER_CRON_TURNSTART_CMD=" + turnstart,
		"KYBER_GOAL_CMD=" + filepath.Join(dir, "missing-goal-hook"),
	}
}

// Happy path: both signals land in the managed config and the sentinel — the
// contract kyber-job-dispatch reads — is armed. Also pins that registering the
// hooks does not cost the managed settings that share the file (kyber#160):
// the hook TABLES must come after every top-level key, or `model` would be
// parsed as a member of the last table instead of a top-level setting.
func TestStartCodex_CronHooks_RegistersBothSignalsAndArmsSentinel(t *testing.T) {
	home := t.TempDir()
	sentinel, managed, env := cronHookEnv(t, true, true)
	env = append(env, "CODEX_MODEL=gpt-5.6-sol")

	out, err := runBoot(t, home, "", stubBin(t), env...)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	body, readErr := os.ReadFile(managed)
	if readErr != nil {
		t.Fatalf("managed config not written: %v\n%s", readErr, out)
	}
	got := string(body)
	for _, want := range []string{
		"[[hooks.UserPromptSubmit]]",
		"[[hooks.Stop]]",
		"kyber-cron-turn-start",
		"kyber-cron-postrun",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("managed config missing %q:\n%s", want, got)
		}
	}
	// The clear command must ride inside the Stop hook's command string, and it
	// must be a FRESH-CONVERSATION command. This is the whole point of the
	// flag: `/compact` summarizes the thread and carries the summary forward,
	// so a job firing unattended would still see every earlier run's context —
	// measured against 0.146.0, a token planted before `/compact` was still in
	// the next turn's upstream request, and was gone after `/clear`. Asserting
	// the VALUE rather than "some clear text is present" is what makes this
	// catch a regression back to compaction.
	if !strings.Contains(got, "KYBER_CLEAR_SESSION_TEXT=/clear") {
		t.Errorf("Stop hook does not carry a fresh-conversation clear command:\n%s", got)
	}
	if strings.Contains(got, "KYBER_CLEAR_SESSION_TEXT=/compact") {
		t.Errorf("Stop hook uses compaction, which retains prior-job context and breaks "+
			"the clearContextAfter contract:\n%s", got)
	}
	// kyber#160's settings must survive, and `model` must still be top-level.
	for _, want := range []string{"approval_policy", "sandbox_mode", "tui.resume_cwd"} {
		if !strings.Contains(got, want) {
			t.Errorf("registering hooks dropped the managed setting %q:\n%s", want, got)
		}
	}
	modelAt := strings.Index(got, "model = ")
	if modelAt < 0 {
		t.Fatalf("managed config lost the model setting:\n%s", got)
	}
	if firstTable := strings.Index(got, "[["); firstTable >= 0 && modelAt > firstTable {
		t.Errorf("model is written after a [[table]] header, so TOML reads it as part of that table:\n%s", got)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("sentinel not armed after a complete registration: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "cron context hooks registered") {
		t.Errorf("boot did not report registration:\n%s", out)
	}
}

func TestStartCodex_RegistersManagedGoalHookIndependently(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	managed := filepath.Join(dir, "managed_config.toml")
	goal := filepath.Join(dir, "kyber-goal-start")
	if err := os.WriteFile(goal, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, home, "", stubBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"KYBER_GOAL_CMD="+goal,
		"KYBER_CRON_POSTRUN_CMD=/missing/postrun",
		"KYBER_CRON_TURNSTART_CMD=/missing/turnstart",
		"KYBER_TASK_RECEIPT_CMD=/missing/receipt",
	)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	body, err := os.ReadFile(managed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), goal) || !strings.Contains(string(body), "[[hooks.UserPromptSubmit]]") {
		t.Fatalf("goal hook not registered:\n%s", body)
	}
}

func TestStartCodex_CronHooks_DoesNotClaimRegistrationWhenSentinelWriteFails(t *testing.T) {
	home := t.TempDir()
	_, managed, env := cronHookEnv(t, true, true)
	blockedParent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedParent, []byte("blocked"), 0o644); err != nil {
		t.Fatal(err)
	}
	env[0] = "KYBER_CRON_POSTRUN_SENTINEL=" + filepath.Join(blockedParent, "sentinel")

	out, err := runBoot(t, home, "", stubBin(t), env...)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(managed); err != nil {
		t.Fatalf("managed hooks were not registered: %v\n%s", err, out)
	}
	got := string(out)
	if strings.Contains(got, "[kyber] cron context hooks registered\n") {
		t.Fatalf("boot claimed cron hooks despite an unwritable sentinel:\n%s", got)
	}
	if !strings.Contains(got, "could not create cron context hook state directory") ||
		!strings.Contains(got, "sentinel unavailable; feature disabled") {
		t.Fatalf("boot did not report the sentinel failure:\n%s", got)
	}
}

// Both-or-neither: when only ONE of the two hook commands is installed, only
// that half can be registered, and the sentinel must stay absent. Half-wired is
// worse than not claiming the capability — arming without consuming leaks
// markers and mutes exclusive; consuming without arming clears context on an
// unrelated turn.
func TestStartCodex_CronHooks_PartialRegistrationLeavesSentinelAbsent(t *testing.T) {
	home := t.TempDir()
	// Turn-start present, turn-end missing.
	sentinel, managed, env := cronHookEnv(t, true, false)

	// A stale sentinel from a boot that DID have both signals must be cleared,
	// not merely left uncreated.
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatalf("mkdir sentinel dir: %v", err)
	}
	if err := os.WriteFile(sentinel, nil, 0o644); err != nil {
		t.Fatalf("seed stale sentinel: %v", err)
	}

	out, err := runBoot(t, home, "", stubBin(t), env...)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	body, _ := os.ReadFile(managed)
	got := string(body)
	if !strings.Contains(got, "[[hooks.UserPromptSubmit]]") {
		t.Errorf("the available half was not registered, so this does not exercise the partial case:\n%s", got)
	}
	if strings.Contains(got, "[[hooks.Stop]]") {
		t.Errorf("registered a Stop hook whose command is not installed:\n%s", got)
	}
	if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
		t.Errorf("sentinel survived a half-registered managed config (err=%v)\n%s", statErr, out)
	}
	if !strings.Contains(string(out), "cron context hooks incomplete; feature disabled") {
		t.Errorf("boot did not warn about the incomplete registration:\n%s", out)
	}
}

// Neither signal available: no hook tables are written at all and the sentinel
// stays absent, so both flags stay accepted-but-inert rather than half-working.
// HC-06/07: missing cron hooks must disable cron controls without suppressing
// the independently installed task receipt hook. Never depend on host tools.
func TestStartCodex_CronHooks_CommandsMissingLeavesSentinelAbsent(t *testing.T) {
	for _, receiptInstalled := range []bool{false, true} {
		t.Run(fmt.Sprintf("receipt-installed-%t", receiptInstalled), func(t *testing.T) {
			home := t.TempDir()
			sentinel, managed, env := cronHookEnv(t, false, false)
			receipt := filepath.Join(t.TempDir(), "receipt-hook")
			if receiptInstalled {
				if err := os.WriteFile(receipt, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			env = append(env, "KYBER_TASK_RECEIPT_CMD="+receipt)
			if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sentinel, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := runBoot(t, home, "", stubBin(t), env...)
			if err != nil {
				t.Fatalf("boot failed: %v\n%s", err, out)
			}
			body, err := os.ReadFile(managed)
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{"kyber-cron-turn-start", "kyber-cron-postrun", "[[hooks.Stop]]"} {
				if strings.Contains(string(body), forbidden) {
					t.Errorf("missing cron capability was registered: %s", forbidden)
				}
			}
			if got := strings.Contains(string(body), receipt+" codex"); got != receiptInstalled {
				t.Errorf("independent receipt hook registered=%t, want %t", got, receiptInstalled)
			}
			if !receiptInstalled && strings.Contains(string(body), "[[hooks.") {
				t.Error("hook registered without installed command")
			}
			if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
				t.Errorf("stale cron sentinel survived: %v", err)
			}
			if !strings.Contains(string(out), "cron context hooks incomplete; feature disabled") {
				t.Errorf("missing feature warning: %s", out)
			}
		})
	}
}

// stopHookCommand pulls the `command` string out of the [[hooks.Stop]] block of
// a rendered managed config. Parsing what was WRITTEN — rather than
// re-deriving the string in the test — is what makes the delivery test below
// exercise the same bytes Codex will execute.
func stopHookCommand(t *testing.T, toml string) string {
	t.Helper()
	at := strings.Index(toml, "[[hooks.Stop]]")
	if at < 0 {
		t.Fatalf("no [[hooks.Stop]] block in managed config:\n%s", toml)
	}
	for _, line := range strings.Split(toml[at:], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "command = ") {
			continue
		}
		cmd, err := strconv.Unquote(strings.TrimPrefix(line, "command = "))
		if err != nil {
			t.Fatalf("Stop hook command is not a quoted TOML string (%q): %v", line, err)
		}
		return cmd
	}
	t.Fatalf("[[hooks.Stop]] block has no command:\n%s", toml)
	return ""
}

// End-to-end for the half of clearContextAfter that Kyber owns: what the Stop
// hook actually DELIVERS to the Codex pane.
//
// The narrower assertion in the happy-path test reads a string out of the
// generated TOML. That is one hop short of the thing the contract is about —
// the text that reaches the runtime — and it would still pass if
// kyber-cron-postrun dropped or rewrote the value on the way through. So this
// test takes the Stop hook's command string VERBATIM out of the file the boot
// just wrote, runs it through the REAL images/agent-base/scripts/kyber-cron-postrun
// against an armed marker, and records what the clear command is finally
// invoked with.
//
// The environment deliberately does NOT set KYBER_CLEAR_SESSION_TEXT: the only
// way `/clear` can reach the recorder is inside the hook command string that
// start-codex.sh rendered.
//
// What this CANNOT prove is Codex's own semantics for that text — that `/clear`
// starts a fresh conversation while `/compact` carries a summary forward. That
// needs the real binary and a live turn; it was measured against 0.146.0 and
// the method and result are recorded in images/codex/INSTALL_NOTES.md.
func TestStartCodex_CronHooks_StopHookDeliversAFreshConversationCommand(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	realPostrun, err := os.ReadFile(filepath.Join(wd, "..", "agent-base", "scripts", "kyber-cron-postrun"))
	if err != nil {
		t.Fatalf("read the real postrun script: %v", err)
	}

	dir := t.TempDir()
	postrun := filepath.Join(dir, "kyber-cron-postrun")
	turnstart := filepath.Join(dir, "kyber-cron-turn-start")
	if err := os.WriteFile(postrun, realPostrun, 0o755); err != nil {
		t.Fatalf("install the real postrun: %v", err)
	}
	if err := os.WriteFile(turnstart, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("install turn-start stub: %v", err)
	}

	managed := filepath.Join(dir, "etc", "managed_config.toml")
	out, err := runBoot(t, t.TempDir(), "", stubBin(t),
		"KYBER_CRON_POSTRUN_SENTINEL="+filepath.Join(dir, "run", "sentinel"),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"KYBER_CRON_POSTRUN_CMD="+postrun,
		"KYBER_CRON_TURNSTART_CMD="+turnstart,
	)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	body, err := os.ReadFile(managed)
	if err != nil {
		t.Fatalf("managed config not written: %v\n%s", err, out)
	}
	hookCmd := stopHookCommand(t, string(body))

	// An armed marker for a job that asked for a clear — exactly what
	// kyber-job-dispatch writes and kyber-cron-turn-start arms.
	pending := filepath.Join(dir, "pending")
	if err := os.MkdirAll(pending, 0o755); err != nil {
		t.Fatalf("mkdir pending: %v", err)
	}
	marker := filepath.Join(pending, "nightly")
	if err := os.WriteFile(marker, []byte("state=armed\nclear_context=true\n"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	// The recorder stands in for kyber-compact-session, the last hop before
	// tmux pastes the text into the Codex pane.
	record := filepath.Join(dir, "delivered.txt")
	clearCmd := filepath.Join(dir, "clear-cmd")
	if err := os.WriteFile(clearCmd,
		[]byte("#!/usr/bin/env bash\nprintf '%s\\n' \"$@\" > "+record+"\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write recorder: %v", err)
	}

	logFile := filepath.Join(dir, "postrun.log")
	hook := exec.Command("/bin/sh", "-c", hookCmd)
	hook.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"KYBER_CRON_PENDING_DIR=" + pending,
		"KYBER_CRON_POSTRUN_LOG=" + logFile,
		"KYBER_CLEAR_SESSION_CMD=" + clearCmd,
	}
	if hookOut, err := hook.CombinedOutput(); err != nil {
		t.Fatalf("Stop hook command failed: %v\n%s", err, hookOut)
	}

	delivered, err := os.ReadFile(record)
	if err != nil {
		logBytes, _ := os.ReadFile(logFile)
		t.Fatalf("the Stop hook never reached the clear command: %v\nlog:\n%s", err, logBytes)
	}
	got := strings.TrimSpace(string(delivered))
	if got == "/compact" {
		t.Fatalf("the Stop hook delivers %q: compaction summarizes the thread and carries "+
			"the summary forward, so every later job still sees earlier runs — the exact "+
			"cross-contamination clearContextAfter exists to stop", got)
	}
	if got != "/clear" {
		t.Fatalf("the Stop hook delivers %q, want the fresh-conversation command %q", got, "/clear")
	}

	// The marker must be gone too, or --exclusive stays latched for this job.
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("armed marker survived the Stop hook (err=%v): exclusive stays latched", err)
	}
}

// runBootUmask is runBoot with a restrictive umask, modelling the real failure:
// in the pod the managed config is created through `sudo`, so it inherits
// root's umask rather than the agent user's. A 0077 umask reproduces that
// without needing root in CI.
func runBootUmask(t *testing.T, home, authJSON, path, umask string, extraEnv ...string) ([]byte, error) {
	t.Helper()
	persistRoot := t.TempDir()
	installer := filepath.Join(persistRoot, "test-installer")
	if err := os.WriteFile(installer, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", "-c",
		"umask "+umask+"; exec /bin/bash "+scriptPath(t))
	env := []string{
		"HOME=" + home,
		"CODEX_HOME=" + filepath.Join(home, ".codex"),
		"KYBER_PERSIST_ROOT=" + persistRoot,
		"KYBER_HARNESS_INSTALLER=" + installer,
		"PATH=" + path,
		"SKIP_CODEX_LAUNCH=1",
		"AGENT_NAME=unit-test",
		"KYBER_MANAGED_CODEX_CONFIG=" + filepath.Join(persistRoot, "etc", "codex", "managed_config.toml"),
	}
	if authJSON != "" {
		env = append(env, "CODEX_AUTH_JSON="+authJSON)
	}
	env = append(env, extraEnv...)
	cmd.Env = env
	return cmd.CombinedOutput()
}

// The managed config and its directory must stay readable by the agent user.
// Created through sudo they inherit root's umask (0700/0600); codex then cannot
// traverse /etc/codex, its probe for requirements.toml returns EACCES rather
// than ENOENT, and it refuses to load ANY configuration — so every codex
// command fails and the agent crash-loops. Regression for kyber-canary
// 2026-08-28.
func TestStartCodexManagedConfigIsReadableByTheAgentUser(t *testing.T) {
	home := t.TempDir()
	managed := filepath.Join(t.TempDir(), "codex", "managed_config.toml")

	out, err := runBootUmask(t, home, secretCred, stubMCPBin(t), "077",
		"KYBER_MANAGED_CODEX_CONFIG="+managed)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	fi, err := os.Stat(managed)
	if err != nil {
		t.Fatalf("managed config not written: %v", err)
	}
	if perm := fi.Mode().Perm(); perm&0o044 == 0 {
		t.Fatalf("managed config mode %o is not readable by the agent user", perm)
	}

	di, err := os.Stat(filepath.Dir(managed))
	if err != nil {
		t.Fatal(err)
	}
	// Needs r-x for others: without the x bit codex cannot even stat
	// requirements.toml, which is the failure that took canary down.
	if perm := di.Mode().Perm(); perm&0o005 != 0o005 {
		t.Fatalf("managed config dir mode %o is not traversable by the agent user", perm)
	}
}

// A failed redirection is reported by the SHELL, before the command's own
// 2>/dev/null applies, so probing writability with `: >> "$file"` leaked
// "Permission denied" into every boot log even when the sudo fallback then
// succeeded. Asserted against the script source rather than a boot run: the
// leak only appears when the target is root-owned, which a CI test cannot
// arrange, and a runtime test that cannot reproduce the bug is worse than
// none — it would report safety it never checked.
func TestStartCodexProbesWritabilityWithoutRedirecting(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(script), `: >> "$_target"`) {
		t.Fatal("start-codex.sh probes writability with a redirection again; " +
			"a failed redirect is the shell's own error and leaks past 2>/dev/null")
	}
	if !strings.Contains(string(script), "kyber_managed_config_writable") {
		t.Fatal("start-codex.sh no longer probes writability with a test builtin")
	}
}

// The managed config is best-effort: the launch command passes
// --ask-for-approval and --sandbox explicitly, so a settings file Kyber cannot
// write must degrade to a warning, never abort the boot.
//
// This covers the path where the location cannot be created at all. The
// narrower case — the initial write succeeds but a later append fails — cannot
// be arranged from outside the script, so the guard for it is asserted against
// the source in TestStartCodexAppendsToManagedConfigAreNonFatal.
func TestStartCodexSurvivesAnUnwritableManagedConfig(t *testing.T) {
	home := t.TempDir()
	// A path whose parent cannot be created: /proc rejects mkdir even for root.
	managed := "/proc/kyber-not-a-real-dir/managed_config.toml"

	out, err := runBoot(t, home, secretCred, stubMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"CODEX_MODEL=claude-sonnet-5",
		"KYBER_TELEGRAM_MCP_URL=http://127.0.0.1:14004/mcp")
	if err != nil {
		t.Fatalf("boot aborted on an unwritable managed config: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "could not write") {
		t.Fatalf("boot did not warn about the unwritable managed config:\n%s", out)
	}
	// The agent's own config must still converge — the two are independent.
	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), "[mcp_servers.kyber_telegram]") {
		t.Fatalf("MCP convergence was skipped because the managed config failed:\n%s", config)
	}
}

// Every append to the managed config must be `||`-guarded. The script runs
// under `set -euo pipefail`, so an unguarded failing pipeline exits the whole
// script — and for an agent that means it never starts. A chmod or sudo
// failure while recording the model or the cron hooks is worth a warning, not
// a dead agent.
//
// Asserted against the source because the failure needs a target that is
// writable for the first write and not for a later one, which a test cannot
// arrange from outside.
func TestStartCodexAppendsToManagedConfigAreNonFatal(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(script), "\n")
	found := 0
	for i, line := range lines {
		if !strings.Contains(line, "kyber_append_managed_config \"$KYBER_MANAGED_CODEX_CONFIG\"") {
			continue
		}
		found++
		guarded := strings.Contains(line, "||")
		if !guarded && i+1 < len(lines) {
			guarded = strings.HasPrefix(strings.TrimSpace(lines[i+1]), "||")
		}
		if !guarded {
			t.Fatalf("start-codex.sh:%d appends to the managed config without a `||` guard; "+
				"under set -e a failure here kills the whole boot:\n  %s", i+1, strings.TrimSpace(line))
		}
	}
	if found == 0 {
		t.Fatal("no managed-config append sites found — has the helper been renamed?")
	}
}

// An agent already poisoned by the 0700 /etc/codex from #160 must repair
// itself on the next boot — even though it still exits 42.
//
// That combination is the whole point. A 0700 managed-config directory stops
// codex loading ANY configuration, so `codex login status` fails, the
// device-auth branch runs, it cannot complete either, and the script exits 42.
// The full managed-settings write (which fixes the mode) lives far below that
// exit, so #165 repaired new agents and could never reach an already-broken
// one: every boot died before the chmod. /etc is on /persist under rootfs
// persistence, so the bad directory survives image updates and the agent stays
// broken forever.
//
// The repair therefore has to run before the first codex invocation, and this
// test pins that ordering by asserting the mode is fixed on a boot that fails.
func TestStartCodexRepairsAPoisonedManagedConfigBeforeGivingUp(t *testing.T) {
	managedDir := filepath.Join(t.TempDir(), "codex")
	if err := os.MkdirAll(managedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	managed := filepath.Join(managedDir, "managed_config.toml")
	if err := os.WriteFile(managed, []byte("approval_policy = \"never\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Ends the auth session immediately with Kyber's marker still in place, so
	// the boot takes the exit-42 path — exactly what a poisoned agent does.
	path, _, donePath := stubDeviceAuthBin(t)
	if err := os.WriteFile(donePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stubDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stubDir, "tmux"), []byte(`#!/usr/bin/env bash
case "${1:-}" in
  new-session) exit 0 ;;
  has-session) exit 1 ;;
  *) exit 0 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runBoot(t, t.TempDir(), `{}`, stubDir+":"+path,
		"KYBER_MANAGED_CODEX_CONFIG="+managed)
	if err == nil {
		t.Fatalf("expected the exit-42 path for this fixture:\n%s", out)
	}

	di, statErr := os.Stat(managedDir)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if perm := di.Mode().Perm(); perm&0o005 != 0o005 {
		t.Fatalf("a boot that exits 42 left the managed config dir at %o — "+
			"a poisoned agent can never repair itself:\n%s", perm, out)
	}
	fi, statErr := os.Stat(managed)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if perm := fi.Mode().Perm(); perm&0o044 == 0 {
		t.Fatalf("managed config left at %o, unreadable by the agent user", perm)
	}
}

// The suite must never write outside its own temp dirs. This is the defect
// that broke k-2so: KYBER_MANAGED_CODEX_CONFIG defaults to the real
// /etc/codex/managed_config.toml, sixteen pre-existing tests never overrode
// it, and running them wrote a root-owned directory onto the machine. Inside
// an agent pod — whose root filesystem is persistent — that survived every
// restart and locked codex out of its own configuration.
//
// Asserted on the boot's own output rather than on the filesystem: a check
// that /etc/codex does not exist would pass on any machine where an earlier
// run had already created it — precisely the machine that most needs the
// warning. The boot reports the path it wrote, so that report is the evidence.
func TestRunBootRedirectsTheManagedConfigAwayFromTheSystemPath(t *testing.T) {
	home := t.TempDir()
	out, err := runBoot(t, home, secretCred, stubMCPBin(t))
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	// Match the ABSOLUTE system path, not any path ending in it — the
	// redirected temp path also contains "/etc/codex/managed_config.toml",
	// which is how the first version of this test failed for the wrong reason.
	if strings.Contains(string(out), "written to /etc/codex/") {
		t.Fatalf("the suite wrote to the real system config path:\n%s", out)
	}
	if !strings.Contains(string(out), "Codex managed settings written to") {
		t.Fatalf("boot did not report writing a managed config at all:\n%s", out)
	}
}

// End-state guard for the credential block: the managed config stays readable
// and auth.json stays owner-only.
//
// This does NOT by itself prove the umask is restored — kyber_ensure_mode
// chmods the managed config explicitly, which masks a leaked umask on today's
// code. It did not mask it on 2026-08-27, when the managed-config write
// existed and those chmods did not, and k-2so's /etc/codex came out 0700 and
// locked its runtime out for eighteen hours. The pairing itself is asserted in
// TestStartCodexPairsTheCredentialUmaskWithARestore; this test guards the
// outcome those two mechanisms are jointly responsible for.
func TestStartCodexCredentialWritesLeaveEverythingReadable(t *testing.T) {
	home := t.TempDir()
	managedDir := filepath.Join(t.TempDir(), "codex")
	managed := filepath.Join(managedDir, "managed_config.toml")

	// secretCred is non-empty, so the credential block — and its umask 077 —
	// runs. On today's code kyber_ensure_mode would correct the mode even if
	// the umask leaked; this pins the end state both mechanisms owe.
	out, err := runBoot(t, home, secretCred, stubMCPBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+managed)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}

	fi, err := os.Stat(managed)
	if err != nil {
		t.Fatalf("managed config not written: %v", err)
	}
	if perm := fi.Mode().Perm(); perm&0o044 == 0 {
		t.Fatalf("managed config is %o — unreadable by the agent user", perm)
	}
	di, err := os.Stat(managedDir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm&0o005 != 0o005 {
		t.Fatalf("managed config dir is %o — not traversable by the agent user", perm)
	}

	// The credential itself must still be owner-only; the fix must not have
	// loosened what the umask was there to protect.
	ai, err := os.Stat(filepath.Join(home, ".codex", "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := ai.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("auth.json is %o — it must stay owner-only", perm)
	}
}

// A umask is process-wide. The credential block tightens it to 0077 so
// auth.json is owner-only, and must put it back: every file and directory
// created later in the boot inherits it otherwise. That is how k-2so's
// /etc/codex was created 0700 on 2026-08-27, before the explicit chmods
// existed to paper over it.
//
// Asserted on the source because the effect is currently invisible at
// runtime — kyber_ensure_mode chmods the managed config regardless, so a
// filesystem check passes either way. A test that cannot fail on the bug it
// names is worse than none, so this checks the one thing that is actually
// load-bearing: that the tightening is paired with a restore.
func TestStartCodexPairsTheCredentialUmaskWithARestore(t *testing.T) {
	script, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	body := string(script)
	if !strings.Contains(body, "umask 077") {
		t.Fatal("credential block no longer tightens the umask — auth.json would be world-readable")
	}
	if !strings.Contains(body, `umask "$_prev_umask"`) {
		t.Fatal("umask 077 is set without a restore; every later file in the boot inherits it")
	}
	if strings.Index(body, "umask 077") > strings.Index(body, `umask "$_prev_umask"`) {
		t.Fatal("the umask restore appears before the tightening")
	}
}

// ---- MAT-15: the corrupt-config recovery must precede authentication --------

// stubConfigCoupledBin writes a `codex` that behaves the way the real one does
// when its configuration will not parse: EVERY subcommand fails, `login status`
// included. Existing stubs let `login status` succeed regardless of the config,
// which is why they could not see this bug.
//
// That coupling is the whole of MAT-15. A corrupt ~/.codex/config.toml made the
// credential check fail, which sent the boot into a device-authorization flow
// nobody could answer, and it exited 42 — before reaching the recovery that
// would have fixed the file. `--version` still succeeds here because it did on
// the stranded agent: the boot cleared the runtime probe and died at device
// auth, not before it.
//
// The tmux stub records whether device authorization was started and reports no
// live session, so the boot's wait loop terminates instead of hanging.
func stubConfigCoupledBin(t *testing.T) (path, deviceLog string) {
	t.Helper()
	dir := t.TempDir()
	deviceLog = filepath.Join(dir, "device-auth.log")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
	}
	write("codex", `
if [ "${1:-}" = "--version" ]; then echo "codex-cli 0.150.1"; exit 0; fi
if grep -q UNPARSEABLE "$CODEX_HOME/config.toml" 2>/dev/null; then
  echo "Error loading configuration: expected '.', '=' or newline" >&2
  exit 1
fi
exit 0`)
	write("tmux", `
case "${1:-}" in
  new-session) printf '%s\n' "$*" >> "$DEVICE_LOG"; exit 0 ;;
  has-session) exit 1 ;;
  *)           exit 0 ;;
esac`)
	write("curl", `exit 0`)
	write("npm", `exit 0`)
	write("sudo", `exec "$@"`)
	return dir + ":" + os.Getenv("PATH"), deviceLog
}

// An agent whose own config.toml stops parsing must recover on the next boot
// and come up Running.
//
// Before this fix it did not. The recovery lived ~250 lines below the
// credential block, so the boot never reached it: `codex login status` failed
// on the unreadable config, device authorization started, nobody answered it,
// and the script exited 42 into NeedsAuth. The file is on the agent's
// persistent volume, so every subsequent boot repeated it, and re-authorising
// could not help because `codex login` must read the configuration too. There
// was no way out through any Kyber surface — the Shell is unavailable while the
// runtime container is down.
//
// Verified to fail against origin/main with `exit status 42`.
func TestStartCodex_CorruptUserConfigRecoversBeforeAuthentication(t *testing.T) {
	home := t.TempDir()
	const corrupt = "UNPARSEABLE ((( not toml\n= = =\n"
	managed := seedCodexConfig(t, home, corrupt)
	path, deviceLog := stubConfigCoupledBin(t)

	out, err := runBoot(t, home, secretCred, path,
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"DEVICE_LOG="+deviceLog)
	if err != nil {
		t.Fatalf("a corrupt config.toml stranded the boot instead of being recovered: %v\n%s", err, out)
	}

	if _, statErr := os.Stat(deviceLog); statErr == nil {
		t.Fatalf("device authorization was started for a config problem, not a credential problem:\n%s", out)
	}
	if strings.Contains(string(out), "device authorization") {
		t.Fatalf("boot entered the device-authorization path:\n%s", out)
	}

	backup, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml.corrupt"))
	if err != nil {
		t.Fatalf("corrupt config was not preserved for diagnosis: %v", err)
	}
	if string(backup) != corrupt {
		t.Fatalf("backup does not hold the original file:\ngot:\n%s\nwant:\n%s", backup, corrupt)
	}
	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "UNPARSEABLE") {
		t.Fatalf("config.toml was not reset:\n%s", config)
	}
	if !strings.Contains(string(out), "recovered unparseable") {
		t.Fatalf("recovery was not reported in the boot log:\n%s", out)
	}
}

// The credential that was valid before the corruption must still be valid
// after it. Recovery resets config.toml, not auth.json — a repair that cost the
// agent its login would just be the NeedsAuth outcome by another route.
func TestStartCodex_CorruptUserConfigRecoveryKeepsCredential(t *testing.T) {
	home := t.TempDir()
	managed := seedCodexConfig(t, home, "UNPARSEABLE ((( not toml\n")
	path, deviceLog := stubConfigCoupledBin(t)

	out, err := runBoot(t, home, secretCred, path,
		"KYBER_MANAGED_CODEX_CONFIG="+managed,
		"DEVICE_LOG="+deviceLog)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	if got := readAuth(t, home); got != secretCred {
		t.Fatalf("recovery altered the credential:\ngot:  %s\nwant: %s", got, secretCred)
	}
}

// The ordering is the fix, so pin it in the script itself. A future edit that
// moves the recovery back below the credential block would reintroduce MAT-15
// while every behavioural test above still passed on stubs that do not couple
// config parsing to `login status`.
func TestStartCodex_ConfigRecoveryPrecedesCredentialBlock(t *testing.T) {
	body, err := os.ReadFile(scriptPath(t))
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)

	recovery := strings.Index(script, "kyber_recover_user_config() {")
	if recovery < 0 {
		t.Fatal("kyber_recover_user_config is gone; if it was renamed, update this guard rather than deleting it")
	}
	invocation := strings.Index(script, "if ! kyber_recover_user_config; then")
	if invocation < 0 {
		t.Fatal("the recovery is defined but never called")
	}
	deviceAuth := strings.Index(script, "starting device authorization")
	if deviceAuth < 0 {
		t.Fatal("device-authorization block not found")
	}
	if invocation > deviceAuth {
		t.Fatalf("the config recovery runs after device authorization (offsets %d > %d) — this is MAT-15", invocation, deviceAuth)
	}
}

// An agent with spec.inference authenticates through the provider table's
// env_key. `codex login --with-api-key` would try to register the key WITH
// OPENAI and exit 42 on a key that was never an OpenAI one; device
// authorization is equally wrong, since the agent has a credential.
func TestStartCodexInferenceEndpointSkipsBothLoginPaths(t *testing.T) {
	home := t.TempDir()
	bin := t.TempDir()
	marker := filepath.Join(home, "login-called")
	stub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
if [ "$1" = login ]; then printf called > "$LOGIN_MARKER"; exit 0; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "managed_config.toml")
	out, err := runBoot(t, home, "", bin+":"+stubBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+cfg,
		"KYBER_INFERENCE_BASE_URL=https://llm.example.com/v1",
		"KYBER_INFERENCE_PROVIDER=kyber-endpoint",
		"OPENAI_API_KEY=endpoint-key-value",
		"CODEX_MODEL=qwen3.6-35b-a3b",
		"LOGIN_MARKER="+marker)
	if err != nil {
		t.Fatalf("endpoint boot failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("codex login must not run for an inference-endpoint agent")
	}
	if strings.Contains(string(out), "device authorization") {
		t.Error("device authorization must not start for an inference-endpoint agent")
	}
	if strings.Contains(string(out), "endpoint-key-value") {
		t.Fatal("the endpoint credential was logged")
	}
}

// Missing credential is still fatal, so a misconfigured endpoint agent lands in
// NeedsAuth rather than running against an endpoint it cannot authenticate to.
func TestStartCodexInferenceEndpointRequiresItsCredential(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, t.TempDir(), "", bin+":"+stubBin(t),
		"KYBER_INFERENCE_BASE_URL=https://llm.example.com/v1")
	if err == nil || !strings.Contains(string(out), "inference-endpoint credential is missing") {
		t.Fatalf("a missing endpoint credential was accepted: %v\n%s", err, out)
	}
}

// TOML ordering is the fragile part: model_provider is a top-level key and
// [model_providers.*] is a table, so a top-level key written after any table
// header is silently parsed as a member of that table and Codex never sees the
// provider selection.
func TestStartCodexRendersProviderWithTopLevelKeysIntact(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "managed_config.toml")
	out, err := runBoot(t, t.TempDir(), "", bin+":"+stubBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+cfg,
		"KYBER_INFERENCE_BASE_URL=https://llm.example.com/v1",
		"KYBER_INFERENCE_PROVIDER=kyber-endpoint",
		"OPENAI_API_KEY=endpoint-key-value",
		"CODEX_MODEL=qwen3.6-35b-a3b")
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	body, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	providerAt := strings.Index(text, "[model_providers.kyber-endpoint]")
	if providerAt < 0 {
		t.Fatalf("provider table missing:\n%s", text)
	}
	for _, key := range []string{"model_provider = \"kyber-endpoint\"", "model = \"qwen3.6-35b-a3b\""} {
		at := strings.Index(text, key)
		if at < 0 {
			t.Fatalf("%s missing:\n%s", key, text)
		}
		if at > providerAt {
			t.Errorf("%s is written after the provider table, so TOML parses it as part of that table", key)
		}
	}
	for _, want := range []string{`wire_api = "responses"`, `env_key = "OPENAI_API_KEY"`, `base_url = "https://llm.example.com/v1"`} {
		if !strings.Contains(text, want) {
			t.Errorf("provider table missing %s:\n%s", want, text)
		}
	}
	// The credential value itself must never reach the config.
	if strings.Contains(text, "endpoint-key-value") {
		t.Fatal("the endpoint credential was written into the managed config")
	}
}

// A default Codex agent must render exactly as before.
func TestStartCodexWithoutInferenceWritesNoProvider(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "managed_config.toml")
	out, err := runBoot(t, t.TempDir(), `{"tokens":{"refresh_token":"x"}}`, stubBin(t),
		"KYBER_MANAGED_CODEX_CONFIG="+cfg, "CODEX_MODEL=gpt-5.6-sol")
	if err != nil {
		t.Fatalf("default boot failed: %v\n%s", err, out)
	}
	body, _ := os.ReadFile(cfg)
	if strings.Contains(string(body), "model_providers") || strings.Contains(string(body), "model_provider ") {
		t.Errorf("a default agent must not get a provider block:\n%s", body)
	}
	if !strings.Contains(string(body), `model = "gpt-5.6-sol"`) {
		t.Errorf("default model line missing:\n%s", body)
	}
}

// Codex speaks only the Responses API. An endpoint serving just
// /v1/chat/completions is accepted by write-time validation, boots, passes
// readiness, and then 404s on every turn while reporting healthy. The boot
// probe turns that into a loud failure with a reason.
func TestStartCodexRejectsAnEndpointWithoutTheResponsesAPI(t *testing.T) {
	for _, code := range []string{"404", "405"} {
		t.Run("status="+code, func(t *testing.T) {
			bin := t.TempDir()
			codexStub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
exit 0
`
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(codexStub), 0755); err != nil {
				t.Fatal(err)
			}
			// Stub curl so the probe returns the status under test without a
			// real endpoint.
			curlStub := "#!/usr/bin/env bash\nprintf '" + code + "'\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curlStub), 0755); err != nil {
				t.Fatal(err)
			}
			out, err := runBoot(t, t.TempDir(), "", bin+":"+stubBin(t),
				"KYBER_INFERENCE_BASE_URL=https://chat-only.example.com/v1",
				"OPENAI_API_KEY=endpoint-key-value")
			if err == nil {
				t.Fatalf("a chat-only endpoint was accepted:\n%s", out)
			}
			if !strings.Contains(string(out), "does not serve the Responses API") {
				t.Errorf("boot did not name the cause:\n%s", out)
			}
		})
	}
}

// A reachable endpoint with an accepted credential must boot. A 400 or 403 may
// refer to the probe model, rather than proving the credential is invalid.
func TestStartCodexAcceptsAnEndpointThatServesResponses(t *testing.T) {
	for _, code := range []string{"200", "400", "403"} {
		t.Run("status="+code, func(t *testing.T) {
			bin := t.TempDir()
			codexStub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
exit 0
`
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(codexStub), 0755); err != nil {
				t.Fatal(err)
			}
			curlStub := "#!/usr/bin/env bash\nprintf '" + code + "'\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curlStub), 0755); err != nil {
				t.Fatal(err)
			}
			out, err := runBoot(t, t.TempDir(), "", bin+":"+stubBin(t),
				"KYBER_INFERENCE_BASE_URL=https://llm.example.com/v1",
				"OPENAI_API_KEY=endpoint-key-value")
			if err != nil {
				t.Fatalf("probe status %s blocked the boot: %v\n%s", code, err, out)
			}
			if strings.Contains(string(out), "endpoint-key-value") {
				t.Fatal("the endpoint credential was logged")
			}
		})
	}
}

// curl prints HTTP 000 and exits nonzero for DNS and connection failures. The
// boot should preserve that code so the operator sees the network warning.
func TestStartCodexWarnsWhenInferenceEndpointIsUnreachable(t *testing.T) {
	for _, output := range []string{"000", ""} {
		t.Run("curl-output="+output, func(t *testing.T) {
			bin := t.TempDir()
			codexStub := "#!/usr/bin/env bash\nif [ \"$1\" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(codexStub), 0755); err != nil {
				t.Fatal(err)
			}
			curlStub := "#!/usr/bin/env bash\nprintf '" + output + "'\nexit 6\n"
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curlStub), 0755); err != nil {
				t.Fatal(err)
			}
			out, err := runBoot(t, t.TempDir(), "", bin+":"+stubBin(t),
				"KYBER_INFERENCE_BASE_URL=https://unreachable.example.com/v1",
				"OPENAI_API_KEY=endpoint-key-value")
			if err != nil {
				t.Fatalf("network failure blocked the boot: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "WARNING: could not reach") {
				t.Errorf("network warning missing:\n%s", out)
			}
		})
	}
}

// A rejected endpoint key is an auth failure, not a healthy Codex session.
// Exit 42 lets the controller enter NeedsAuth; its Codex adapter watches the
// endpoint Secret's resourceVersion to resume after rotation.
func TestStartCodexRejectsInferenceEndpointAuthFailure(t *testing.T) {
	for _, code := range []string{"401"} {
		t.Run("status="+code, func(t *testing.T) {
			bin := t.TempDir()
			codexStub := `#!/usr/bin/env bash
if [ "$1" = --version ]; then echo 'codex-cli 0.153.4'; exit 0; fi
exit 0
`
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(codexStub), 0755); err != nil {
				t.Fatal(err)
			}
			curlStub := "#!/usr/bin/env bash\nprintf '" + code + "'\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curlStub), 0755); err != nil {
				t.Fatal(err)
			}
			out, err := runBoot(t, t.TempDir(), "", bin+":"+stubBin(t),
				"KYBER_INFERENCE_BASE_URL=https://llm.example.com/v1",
				"OPENAI_API_KEY=endpoint-key-value")
			if err == nil {
				t.Fatalf("rejected endpoint credential was accepted:\n%s", out)
			}
			if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 42 {
				t.Fatalf("boot error = %v, want exit 42:\n%s", err, out)
			}
			if !strings.Contains(string(out), "credential was rejected") || strings.Contains(string(out), "endpoint-key-value") {
				t.Fatalf("auth rejection was not reported safely:\n%s", out)
			}
		})
	}
}

// TestStartCodexWithoutIdentityRepoBootsInHome (MAT-53): with KYBER_IDENTITY_REPO
// unset and the real shared identity script, boot succeeds, platform continuity
// lands in $HOME/.runtime, and nothing GitHub-specific is set up.
func TestStartCodexWithoutIdentityRepoBootsInHome(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(t.TempDir(), "session-state.json")
	const snapshot = `{"updated_at":"2026-08-06T14:00:03Z","last_activity":"Wrote the notes.","recent_exchanges":[]}`
	if err := os.WriteFile(state, []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, home, secretCred, stubBin(t), "KYBER_SESSION_STATE_FILE="+state)
	if err != nil {
		t.Fatalf("boot failed: %v\n%s", err, out)
	}
	recall, err := os.ReadFile(filepath.Join(home, ".runtime", "session-recall.md"))
	if err != nil {
		t.Fatalf("session recall not rendered into $HOME/.runtime: %v\n%s", err, out)
	}
	if !strings.Contains(string(recall), "Wrote the notes.") {
		t.Errorf("session recall missing last activity:\n%s", recall)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "git-credential-kyber-github")); !os.IsNotExist(err) {
		t.Errorf("identity-repo credential helper installed with no identity repo (stat err=%v)", err)
	}
	if gc, err := os.ReadFile(filepath.Join(home, ".gitconfig")); err == nil && strings.Contains(string(gc), "kyber-github") {
		t.Errorf("~/.gitconfig wires the identity-repo helper with no identity repo:\n%s", gc)
	}
	if strings.Contains(string(out), "shared identity-repo script not found") {
		t.Errorf("boot did not load the real shared identity script:\n%s", out)
	}
}

func TestStartCodexEffortOverrideAndResetPreserveUserConfig(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(t.TempDir(), "managed_config.toml")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	userPath := filepath.Join(home, ".codex", "config.toml")
	user := []byte("model_reasoning_effort = \"low\"\n")
	if err := os.WriteFile(userPath, user, 0o600); err != nil {
		t.Fatal(err)
	}
	path := stubBin(t)
	probe := effortProbe(t, 0)
	for _, effort := range []string{"high", "max", ""} {
		persist := t.TempDir()
		out, err := runBoot(t, home, "", path, "OPENAI_API_KEY=fixture-no-network",
			"KYBER_REQUESTED_CODEX_VERSION=0.146.0", "KYBER_REASONING_EFFORT="+effort,
			"KYBER_MANAGED_CODEX_CONFIG="+config, "CODEX_MODEL=gpt-5.6-sol",
			"KYBER_CODEX_EFFORT_PROBE="+probe, "KYBER_PERSIST_ROOT="+persist,
			"KYBER_SESSION_RESUME=1")
		if err != nil {
			t.Fatalf("effort %q: %v\n%s", effort, err, out)
		}
		launch, err := os.ReadFile(filepath.Join(persist, "last-codex-launch.sh"))
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{`RELAUNCH_CMD=codex\ --model`, `RELAUNCH_CMD=codex\ resume\ --last`} {
			if !strings.Contains(string(launch), command) {
				t.Fatalf("missing command %q in relaunch script:\n%s", command, launch)
			}
		}
		if strings.Contains(string(launch), "model_reasoning_effort") {
			t.Fatalf("command-line effort disables shared work inventory:\n%s", launch)
		}
		data, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		has := strings.Contains(string(data), "model_reasoning_effort =")
		if has != (effort != "") {
			t.Fatalf("managed override after %q: %s", effort, data)
		}
		if effort != "" && !strings.Contains(string(data), fmt.Sprintf("model_reasoning_effort = %q", effort)) {
			t.Fatalf("wrong managed effort: %s", data)
		}
		original, err := os.ReadFile(userPath)
		if err != nil || string(original) != string(user) {
			t.Fatal("agent-owned configuration was modified")
		}
	}
}

func TestStartCodexExplicitEffortRequiresWritableManagedConfig(t *testing.T) {
	out, err := runBoot(t, t.TempDir(), "", stubBin(t), "OPENAI_API_KEY=fixture-no-network",
		"KYBER_REASONING_EFFORT=high", "CODEX_MODEL=gpt-5.6-sol", "KYBER_CODEX_EFFORT_PROBE="+effortProbe(t, 0),
		"KYBER_REQUESTED_CODEX_VERSION=0.146.0",
		"KYBER_MANAGED_CODEX_CONFIG=/proc/kyber-not-a-real-dir/managed_config.toml")
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 43 {
		t.Fatalf("boot without managed effort config: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "Could not write reasoning effort") {
		t.Fatalf("missing managed effort error:\n%s", out)
	}
}

func TestStartCodexEffortRejectsInstalledVersionMismatch(t *testing.T) {
	installer := filepath.Join(t.TempDir(), "refuse-install")
	if err := os.WriteFile(installer, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runBoot(t, t.TempDir(), "", stubBin(t), "KYBER_HARNESS_INSTALLER="+installer, "OPENAI_API_KEY=fixture-no-network", "KYBER_REQUESTED_CODEX_VERSION=0.147.0", "KYBER_REASONING_EFFORT=high")
	if err == nil || !strings.Contains(string(out), "qualified requested runtime version") {
		t.Fatalf("unqualified version allowed: %v\n%s", err, out)
	}
}

func effortProbe(t *testing.T, status int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "effort-probe")
	if err := os.WriteFile(p, []byte(fmt.Sprintf("#!/bin/sh\nexit %d\n", status)), 0755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStartCodexLatestEffortChecksNativeSupport(t *testing.T) {
	for _, probeStatus := range []int{0, 43} {
		path, sudoLog, npmLog := stubVersionInstallBin(t, "0.146.0")
		out, err := runBoot(t, t.TempDir(), "", path, "OPENAI_API_KEY=fixture-no-network", "VERSION_FILE="+filepath.Join(strings.Split(path, ":")[0], "codex.version"), "SUDO_LOG="+sudoLog, "NPM_LOG="+npmLog, "INSTALLER_LOG="+npmLog, "KYBER_HARNESS_INSTALLER="+filepath.Join(strings.Split(path, ":")[0], "kyber-harness-install"), "KYBER_REQUESTED_CODEX_VERSION=latest", "KYBER_REASONING_EFFORT=high", "CODEX_MODEL=gpt-6.1-terra", "KYBER_CODEX_EFFORT_PROBE="+effortProbe(t, probeStatus), "KYBER_MANAGED_CODEX_CONFIG="+filepath.Join(t.TempDir(), "managed.toml"))
		if (err == nil) != (probeStatus == 0) {
			t.Fatalf("probe=%d err=%v output=%s", probeStatus, err, out)
		}
	}
}

// MAT-244: every credential decision at boot is recorded beside auth.json,
// without credential material, and a stored copy that is older than the local
// one it replaces is flagged.
func TestStartCodex_RecordsCredentialDecision(t *testing.T) {
	home := t.TempDir()
	path := stubBin(t)
	logPath := filepath.Join(home, ".codex", ".kyber-credential-decisions.log")
	readLog := func() string {
		t.Helper()
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("no decision log: %v", err)
		}
		for _, secret := range []string{"SECRET-ORIGINAL", "ROTATED-BY-CLI", "OPERATOR-REAUTH"} {
			if strings.Contains(string(data), secret) {
				t.Fatalf("decision log contains credential material %q:\n%s", secret, data)
			}
		}
		return string(data)
	}
	lastLine := func() string {
		lines := strings.Split(strings.TrimSpace(readLog()), "\n")
		return lines[len(lines)-1]
	}

	if out, err := runBoot(t, home, secretCred, path); err != nil {
		t.Fatalf("first boot failed: %v\n%s", err, out)
	}
	if got := lastLine(); !strings.Contains(got, "harness=codex decision=stored-copy-applied reason=no-local-copy") {
		t.Fatalf("first boot recorded %q", got)
	}

	// The CLI refreshes; the Secret is unchanged.
	authPath := filepath.Join(home, ".codex", "auth.json")
	if err := os.WriteFile(authPath, []byte(refreshedCred), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := runBoot(t, home, secretCred, path); err != nil {
		t.Fatalf("second boot failed: %v\n%s", err, out)
	}
	if got := lastLine(); !strings.Contains(got, "decision=local-copy-kept reason=stored-copy-unchanged write_back=pending") {
		t.Fatalf("keep-local boot recorded %q", got)
	}

	// The Secret now holds a different document that was refreshed EARLIER
	// than the local one: the signature of a stale stored copy.
	older := strings.Replace(secretCred, "SECRET-ORIGINAL", "OPERATOR-REAUTH", 1)
	if out, err := runBoot(t, home, older, path); err != nil {
		t.Fatalf("third boot failed: %v\n%s", err, out)
	}
	got := lastLine()
	for _, want := range []string{"decision=stored-copy-applied", "stored_copy=OLDER-THAN-LOCAL", "stored_last_refresh=2026-07-25T20:18:23Z", "local_last_refresh=2026-08-04T20:18:23Z", "warning=local-credential-replaced-by-older-stored-copy"} {
		if !strings.Contains(got, want) {
			t.Fatalf("stale-copy boot recorded %q, missing %q", got, want)
		}
	}
	// Recording must not change the decision: the Secret still wins.
	if readAuth(t, home) != older {
		t.Fatal("the stored copy was not applied")
	}
}
