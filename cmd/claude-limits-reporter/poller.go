package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

const (
	authTimeout  = 30 * time.Second
	usageTimeout = 60 * time.Second

	// maxCommandOutput bounds what is kept of a CLI call's stdout. The usage
	// call prints a few JSON lines of roughly 10 KiB each.
	maxCommandOutput = 4 << 20

	// After this many consecutive 502s from the sidecar (the control plane
	// refused the report, for example because the agent is opted out, or is
	// unreachable) the poller doubles its wait each cycle up to maxBackoff.
	refusalThreshold = 3
	maxBackoff       = time.Hour

	// consentTimeout bounds the per-cycle "is collection enabled" question.
	consentTimeout = 5 * time.Second

	// A sidecar that is still binding at boot is retried sooner than a full
	// interval, a few times.
	quickRetryDelay = time.Minute
	quickRetries    = 3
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
		limit.Scope = truncate(limit.Scope, subscriptionlimits.MaxScopeLength)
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

// truncate cuts s to at most max bytes without splitting a UTF-8 sequence.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// poller runs one read-map-post cycle at a time.
type poller struct {
	run        commandRunner
	workDir    string
	sidecarURL string
	client     *http.Client
	interval   time.Duration
	logf       func(format string, args ...any)

	// envEnabled is the boot-time KYBER_SUBSCRIPTION_USAGE value. It is only
	// the fallback for a cycle whose consent check got no usable answer.
	envEnabled bool
	// lastConsent is the previous cycle's consent outcome, so each outcome
	// is logged when it is entered, not every cycle.
	lastConsent string

	// lastState makes logging edge-triggered: a state is logged when it is
	// entered, not on every cycle it persists.
	lastState string
	// postFailures counts consecutive failed posts; refusals counts
	// consecutive 502s among them.
	postFailures int
	refusals     int
}

// note logs msg only when the poller's state changes.
func (p *poller) note(state, msg string) {
	if p.lastState == state {
		return
	}
	p.lastState = state
	p.logf("%s", msg)
}

// cycle does one poll and returns how long to wait before the next one.
func (p *poller) cycle(ctx context.Context) time.Duration {
	if !p.allowed(ctx) {
		// Opted out: run nothing at all, and start from a clean slate when
		// collection comes back.
		p.postFailures, p.refusals = 0, 0
		p.lastState = ""
		return p.interval
	}
	report, state, msg := p.read(ctx)
	if report == nil {
		p.note(state, msg)
		return p.interval
	}
	status, err := p.post(ctx, report)
	if err == nil {
		p.postFailures, p.refusals = 0, 0
		p.note("reporting", fmt.Sprintf("reporting subscription limits (%d limits)", len(report.Limits)))
		return p.interval
	}
	p.postFailures++
	if status == http.StatusBadGateway {
		p.refusals++
		p.note("refused", "the status sidecar answered 502 (the control plane refused the report or is unreachable); backing off while it lasts")
		return p.refusalDelay()
	}
	p.refusals = 0
	p.note("post-failed", fmt.Sprintf("posting to the status sidecar failed: %v", err))
	if p.postFailures <= quickRetries && quickRetryDelay < p.interval {
		return quickRetryDelay
	}
	return p.interval
}

// Consent outcomes, as kept in lastConsent.
const (
	consentEnabled     = "enabled"
	consentDisabled    = "disabled"
	consentFallbackOn  = "fallback-on"
	consentFallbackOff = "fallback-off"
)

// allowed asks, before anything else in a cycle, whether the operator allows
// collection for this agent. The control plane's answer (through the sidecar)
// is authoritative, so opting out or back in takes effect on the next cycle
// with no pod restart. Without a usable answer (an older control plane or
// sidecar, the sidecar not listening, a malformed body) the boot-time
// KYBER_SUBSCRIPTION_USAGE value decides.
func (p *poller) allowed(ctx context.Context) bool {
	enabled, err := p.askEnabled(ctx)
	var outcome, msg string
	switch {
	case err == nil && enabled:
		outcome = consentEnabled
		if p.lastConsent == consentDisabled || p.lastConsent == consentFallbackOff {
			msg = "subscription usage collection is on for this agent; polling"
		}
	case err == nil:
		outcome = consentDisabled
		msg = "subscription usage collection is off for this agent; not polling until it is turned on"
	case p.envEnabled:
		outcome = consentFallbackOn
		msg = fmt.Sprintf("could not ask whether collection is enabled (%v); polling, as KYBER_SUBSCRIPTION_USAGE is not off", err)
	default:
		outcome = consentFallbackOff
		msg = fmt.Sprintf("could not ask whether collection is enabled (%v); not polling, as KYBER_SUBSCRIPTION_USAGE is off", err)
	}
	if outcome != p.lastConsent {
		p.lastConsent = outcome
		if msg != "" {
			p.logf("%s", msg)
		}
	}
	return outcome == consentEnabled || outcome == consentFallbackOn
}

// askEnabled GETs the sidecar's /subscription-limits. Only a 200 whose body
// has a boolean "enabled" is an answer; everything else is an error. Error
// text names a status or a failure class only, so a persisting failure maps
// to one log line.
func (p *poller) askEnabled(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, consentTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.sidecarURL+"/subscription-limits", nil)
	if err != nil {
		return false, errors.New("invalid sidecar URL")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return false, errors.New("the status sidecar did not answer")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("the status sidecar answered %d", resp.StatusCode)
	}
	var answer struct {
		Enabled *bool `json:"enabled"`
	}
	if err != nil || json.Unmarshal(body, &answer) != nil || answer.Enabled == nil {
		return false, errors.New("the answer was not readable")
	}
	return *answer.Enabled, nil
}

// refusalDelay is the interval until refusalThreshold consecutive 502s, then
// doubles per further 502 up to maxBackoff.
func (p *poller) refusalDelay() time.Duration {
	limit := maxBackoff
	if limit < p.interval {
		limit = p.interval
	}
	delay := p.interval
	for i := refusalThreshold; i <= p.refusals && delay < limit; i++ {
		delay *= 2
	}
	if delay > limit {
		delay = limit
	}
	return delay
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
			Plan:  truncate(displayPlan(plan), subscriptionlimits.MaxPlanLength),
		},
		Limits: limits,
	}, "", ""
}

// post sends the report to the sidecar. It returns the HTTP status (0 when
// the request never got an answer) and a non-nil error for anything but 2xx.
func (p *poller) post(ctx context.Context, report *subscriptionlimits.Report) (int, error) {
	body, err := json.Marshal(report)
	if err != nil {
		return 0, fmt.Errorf("encoding report: %w", err)
	}
	if len(body) > subscriptionlimits.MaxReportBytes {
		return 0, fmt.Errorf("report is %d bytes, over the %d byte cap", len(body), subscriptionlimits.MaxReportBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.sidecarURL+"/subscription-limits", bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("sending report: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("sidecar returned %s", resp.Status)
	}
	return resp.StatusCode, nil
}

// displayPlan turns the CLI's plan identifier into the label the PWA shows
// verbatim: "max_20x" -> "Max 20x", "pro" -> "Pro". Separators become spaces
// and the first letter is capitalised; anything else is left as reported.
func displayPlan(plan string) string {
	plan = strings.Join(strings.FieldsFunc(plan, func(r rune) bool { return r == '_' || r == '-' || r == ' ' }), " ")
	if plan == "" {
		return ""
	}
	return strings.ToUpper(plan[:1]) + plan[1:]
}
