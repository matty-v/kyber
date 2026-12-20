package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
	"github.com/matty-v/kyber/pkg/subscriptionlimits/collector"
)

const (
	authTimeout  = 30 * time.Second
	usageTimeout = 60 * time.Second

	// maxCommandOutput bounds what is kept of a CLI call's stdout. The usage
	// call prints a few JSON lines of roughly 10 KiB each.
	maxCommandOutput = 4 << 20
)

// usageArgs is the one supported way to read the usage report without
// touching the agent (the full flag set was checked live on Claude Code
// 2.1.330, the image pin, and on 2.1.353):
//
//   - `-p "/usage"` answers locally: zero turns, zero tokens, no model request.
//   - --no-session-persistence writes no session file, so the transcript
//     watchers (token reporter, usage collector, transcript tailer) see nothing.
//   - --setting-sources= loads no user/project/local settings, so none of the
//     managed hooks (goal start, task receipt, job turn hooks) fire.
//   - --strict-mcp-config with no --mcp-config starts no MCP server.
//
// The activity mod is not loaded either: it is passed with --plugin-dir on the
// agent's own launch only. Do not add --bare (no report is returned) and do
// not drop any of these flags: a plain `claude -p "/usage"` writes a session
// file and runs the agent's hooks.
var usageArgs = []string{
	"-p", "/usage",
	"--output-format", "stream-json", "--verbose",
	"--max-turns", "1",
	"--no-session-persistence",
	"--setting-sources=",
	"--strict-mcp-config",
}

var authArgs = []string{"auth", "status"}

// commandRunner runs the Claude Code CLI with args in dir and returns its
// stdout. It is the seam tests use so they never start the real CLI.
type commandRunner func(ctx context.Context, dir string, args ...string) ([]byte, error)

// execRunner runs the real CLI: stdin is /dev/null, stdout is captured up to
// maxCommandOutput, stderr is discarded, and the whole process group is
// killed when ctx ends so no Node child outlives a timeout.
func execRunner(bin string) commandRunner {
	return func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = os.Environ()
		out := &cappedBuffer{limit: maxCommandOutput}
		cmd.Stdout = out
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = 5 * time.Second
		err := cmd.Run()
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("timed out: %w", ctx.Err())
		}
		return out.Bytes(), err
	}
}

// cappedBuffer keeps the first limit bytes and drops the rest without
// failing the writer.
type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

// authStatus is the part of `claude auth status` JSON the poller reads.
type authStatus struct {
	LoggedIn         bool   `json:"loggedIn"`
	AuthMethod       string `json:"authMethod"`
	Email            string `json:"email"`
	SubscriptionType string `json:"subscriptionType"`
	PlanTier         string `json:"planTier"`
}

// subscriptionAuthMethod is what `claude auth status` reports for a claude.ai
// subscription sign-in. API-key and third-party-provider agents report
// something else and have no subscription limits.
const subscriptionAuthMethod = "claude.ai"

// errNoReport means the CLI answered without a usage report: an older Claude
// Code, or a sign-in the report is not available for.
var errNoReport = errors.New("no usage report in the output")

// rawLimit is one entry of usage_report.rate_limits.limits[]. The shape is
// documented as experimental, so every field is optional and unknown fields
// are ignored.
type rawLimit struct {
	Kind     string          `json:"kind"`
	Percent  *float64        `json:"percent"`
	ResetsAt string          `json:"resets_at"`
	Scope    json.RawMessage `json:"scope"`
}

type rawScope struct {
	Model   *rawNamed `json:"model"`
	Surface *rawNamed `json:"surface"`
}

type rawNamed struct {
	DisplayName string `json:"display_name"`
}

// parseUsageLimits finds the usage report in the CLI's JSON-lines output and
// returns its limits, each still undecoded.
func parseUsageLimits(output []byte) ([]json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64<<10), maxCommandOutput)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"usage_report"`)) {
			continue
		}
		var msg struct {
			UsageReport *struct {
				RateLimits *struct {
					Limits []json.RawMessage `json:"limits"`
				} `json:"rate_limits"`
			} `json:"usage_report"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.UsageReport == nil || msg.UsageReport.RateLimits == nil {
			continue
		}
		return msg.UsageReport.RateLimits.Limits, nil
	}
	return nil, errNoReport
}

// mapLimits converts the provider's limits to the wire limits. An entry
// without a kind or a percentage is left out: an absent limit is never sent
// as zero.
func mapLimits(raw []json.RawMessage) []subscriptionlimits.Limit {
	limits := make([]subscriptionlimits.Limit, 0, len(raw))
	for _, entry := range raw {
		if len(limits) == subscriptionlimits.MaxLimits {
			break
		}
		var in rawLimit
		if err := json.Unmarshal(entry, &in); err != nil {
			continue
		}
		kind := strings.TrimSpace(in.Kind)
		if kind == "" || in.Percent == nil {
			continue
		}
		name := scopeName(in.Scope)
		limit := subscriptionlimits.Limit{PercentUsed: *in.Percent}
		switch kind {
		case "session":
			limit.Kind = subscriptionlimits.KindSession
		case "weekly_all":
			limit.Kind = subscriptionlimits.KindWeekly
		case "weekly_scoped":
			limit.Kind = subscriptionlimits.KindWeekly
			limit.Scope = name
			if limit.Scope == "" {
				// Keep it apart from the all-models weekly limit.
				limit.Scope = kind
			}
		default:
			limit.Kind = subscriptionlimits.KindOther
			limit.Scope = kind
			if name != "" {
				limit.Scope = kind + ": " + name
			}
		}
		limit.Scope = collector.Truncate(limit.Scope, subscriptionlimits.MaxScopeLength)
		if resetsAt, err := time.Parse(time.RFC3339Nano, in.ResetsAt); err == nil && !resetsAt.IsZero() {
			resetsAt = resetsAt.UTC()
			limit.ResetsAt = &resetsAt
		}
		limits = append(limits, limit)
	}
	return limits
}

// scopeName returns the scope's model display name, else its surface display
// name, else "".
func scopeName(raw json.RawMessage) string {
	var scope rawScope
	if len(raw) == 0 || json.Unmarshal(raw, &scope) != nil {
		return ""
	}
	if scope.Model != nil {
		if name := strings.TrimSpace(scope.Model.DisplayName); name != "" {
			return name
		}
	}
	if scope.Surface != nil {
		return strings.TrimSpace(scope.Surface.DisplayName)
	}
	return ""
}

// poller is the Claude Code reader behind the shared collector: the
// collector asks for consent, posts and backs off; read supplies the report.
type poller struct {
	*collector.Collector
	run     commandRunner
	workDir string
}

// newPoller wires the reader into a shared collector.
func newPoller(cfg collector.Config, run commandRunner, workDir string, logf func(format string, args ...any)) *poller {
	p := &poller{run: run, workDir: workDir}
	p.Collector = collector.New(cfg, p.read, logf)
	return p
}

// read asks the CLI for the account and the usage report. It returns a nil
// report plus a state and message when there is nothing to post. Messages
// never contain the account email or the CLI's output.
func (p *poller) read(ctx context.Context) (*subscriptionlimits.Report, string, string) {
	authCtx, cancelAuth := context.WithTimeout(ctx, authTimeout)
	authOut, authErr := p.run(authCtx, p.workDir, authArgs...)
	cancelAuth()
	var auth authStatus
	if err := json.Unmarshal(bytes.TrimSpace(authOut), &auth); err != nil {
		// `claude auth status` exits non-zero when signed out but may still
		// print its JSON, so the exit status only matters without it.
		if authErr != nil {
			return nil, "auth-failed", fmt.Sprintf("reading the sign-in status failed: %v", authErr)
		}
		return nil, "auth-failed", "the sign-in status was not readable JSON"
	}
	if !auth.LoggedIn || auth.AuthMethod != subscriptionAuthMethod {
		return nil, "not-subscription", "not signed in to a claude.ai subscription; no subscription limits to report"
	}
	email := strings.TrimSpace(auth.Email)
	if email == "" {
		return nil, "no-email", "the sign-in status names no account; no subscription limits to report"
	}

	usageCtx, cancelUsage := context.WithTimeout(ctx, usageTimeout)
	usageOut, usageErr := p.run(usageCtx, p.workDir, usageArgs...)
	cancelUsage()
	rawLimits, err := parseUsageLimits(usageOut)
	if err != nil {
		if usageErr != nil {
			return nil, "usage-failed", fmt.Sprintf("the usage report call failed: %v", usageErr)
		}
		return nil, "no-report", "Claude Code returned no usage report (older version, or not available for this sign-in)"
	}
	limits := mapLimits(rawLimits)
	if len(limits) == 0 {
		return nil, "no-limits", "the usage report lists no limits; nothing to report"
	}

	plan := strings.TrimSpace(auth.PlanTier)
	if plan == "" {
		plan = strings.TrimSpace(auth.SubscriptionType)
	}
	return &subscriptionlimits.Report{
		Provider: subscriptionlimits.ProviderAnthropic,
		Account: subscriptionlimits.Account{
			Email: email,
			Plan:  collector.Truncate(collector.DisplayPlan(plan), subscriptionlimits.MaxPlanLength),
		},
		Limits: limits,
	}, "", ""
}
