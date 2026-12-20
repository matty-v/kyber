package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
	"github.com/matty-v/kyber/pkg/subscriptionlimits/collector"
)

const fixtureEmail = "Operator@Example.com"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	return data
}

// fakeCLI is the exec seam: it answers `auth status` and the usage call from
// fixtures and records every call, so no test starts the real CLI.
type fakeCLI struct {
	auth, usage       []byte
	authErr, usageErr error
	calls             [][]string
	dirs              []string
}

func (f *fakeCLI) run(_ context.Context, dir string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	f.dirs = append(f.dirs, dir)
	if len(args) > 0 && args[0] == "auth" {
		return f.auth, f.authErr
	}
	return f.usage, f.usageErr
}

// fakeSidecar answers the per-cycle consent GET and records posted bodies.
// POSTs get the queued statuses (the last one repeats). GETs answer
// checkStatus (default 200) with checkBody (default {"enabled":true}).
type fakeSidecar struct {
	mu          sync.Mutex
	statuses    []int
	bodies      [][]byte
	paths       []string
	checkStatus int
	checkBody   string
	checks      int
}

func (s *fakeSidecar) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		s.checks++
		status, answer := s.checkStatus, s.checkBody
		if status == 0 {
			status = http.StatusOK
		}
		if answer == "" {
			answer = `{"enabled":true}`
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
		return
	}
	s.bodies = append(s.bodies, body)
	s.paths = append(s.paths, r.Method+" "+r.URL.Path)
	status := http.StatusNoContent
	if len(s.statuses) > 0 {
		status = s.statuses[0]
		if len(s.statuses) > 1 {
			s.statuses = s.statuses[1:]
		}
	}
	w.WriteHeader(status)
}

// setCheck changes what the consent GET answers.
func (s *fakeSidecar) setCheck(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkStatus, s.checkBody = status, body
}

func newTestPoller(t *testing.T, cli *fakeCLI, statuses ...int) (*poller, *fakeSidecar, *[]string) {
	t.Helper()
	sidecar := &fakeSidecar{statuses: statuses}
	srv := httptest.NewServer(sidecar)
	t.Cleanup(srv.Close)
	var logs []string
	p := newPoller(collector.Config{Interval: 5 * time.Minute, SidecarURL: srv.URL, EnvEnabled: true},
		cli.run, "/neutral", func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	p.Client = srv.Client()
	return p, sidecar, &logs
}

func at(t *testing.T, value string) *time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return &parsed
}

func TestCycleMapsUsageReport(t *testing.T) {
	weekReset := "2026-12-24T10:00:00Z"
	tests := []struct {
		name  string
		usage string
		want  []subscriptionlimits.Limit
	}{
		{
			name:  "weekly and weekly scoped to a model",
			usage: "usage_weekly.jsonl",
			want: []subscriptionlimits.Limit{
				{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29, ResetsAt: at(t, weekReset)},
				{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: 54, ResetsAt: at(t, weekReset)},
			},
		},
		{
			name:  "plan with a session limit",
			usage: "usage_session.jsonl",
			want: []subscriptionlimits.Limit{
				{Kind: subscriptionlimits.KindSession, PercentUsed: 12.5, ResetsAt: at(t, "2026-12-20T21:00:00Z")},
				{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29, ResetsAt: at(t, weekReset)},
				{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: 54, ResetsAt: at(t, weekReset)},
			},
		},
		{
			name:  "unknown kinds, unknown fields and malformed entries",
			usage: "usage_unknown_kind.jsonl",
			want: []subscriptionlimits.Limit{
				{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29, ResetsAt: at(t, weekReset)},
				{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: 54, ResetsAt: at(t, weekReset)},
				// Unknown kind with a surface scope.
				{Kind: subscriptionlimits.KindOther, Scope: "monthly_scoped: Claude Code", PercentUsed: 7, ResetsAt: at(t, "2027-01-01T00:00:00Z")},
				// Unknown kind, no scope, no reset time.
				{Kind: subscriptionlimits.KindOther, Scope: "daily_burst", PercentUsed: 3},
				// A scoped weekly limit whose scope is unreadable stays apart
				// from the all-models one; its unparsable reset time is dropped.
				{Kind: subscriptionlimits.KindWeekly, Scope: "weekly_scoped", PercentUsed: 41},
				// Entries without a percentage or a kind, and a non-object,
				// are left out rather than sent as zero.
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, tc.usage)}
			p, sidecar, _ := newTestPoller(t, cli)

			if delay := p.Cycle(context.Background()); delay != p.Interval {
				t.Fatalf("next delay = %s, want the interval %s", delay, p.Interval)
			}
			if len(sidecar.bodies) != 1 {
				t.Fatalf("posted %d reports, want 1", len(sidecar.bodies))
			}
			if sidecar.paths[0] != "POST /subscription-limits" {
				t.Fatalf("posted to %q", sidecar.paths[0])
			}
			// The control plane's own parser must accept exactly what was sent.
			got, err := subscriptionlimits.ParseReport(sidecar.bodies[0])
			if err != nil {
				t.Fatalf("control plane would refuse the report: %v", err)
			}
			want := subscriptionlimits.Report{
				Provider: subscriptionlimits.ProviderAnthropic,
				Account:  subscriptionlimits.Account{Email: strings.ToLower(fixtureEmail), Plan: "Max 20x"},
				Limits:   tc.want,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("report mismatch\n got: %+v\nwant: %+v", got, want)
			}
		})
	}
}

func TestCycleUsesTheSafeInvocationFromANeutralDirectory(t *testing.T) {
	cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
	p, _, _ := newTestPoller(t, cli)
	p.Cycle(context.Background())

	wantCalls := [][]string{
		{"auth", "status"},
		{"-p", "/usage", "--output-format", "stream-json", "--verbose", "--max-turns", "1",
			"--no-session-persistence", "--setting-sources=", "--strict-mcp-config"},
	}
	if !reflect.DeepEqual(cli.calls, wantCalls) {
		t.Fatalf("CLI calls = %q, want %q", cli.calls, wantCalls)
	}
	for _, dir := range cli.dirs {
		if dir != "/neutral" {
			t.Fatalf("CLI ran in %q, want the neutral working directory", dir)
		}
	}
	// Flags that would touch the agent's conversation must never appear.
	for _, forbidden := range []string{"--resume", "-r", "--continue", "-c", "--bare", "--plugin-dir", "--mcp-config"} {
		for _, arg := range usageArgs {
			if arg == forbidden {
				t.Fatalf("usage invocation contains %s", forbidden)
			}
		}
	}
}

func TestCyclePlanFallsBackToSubscriptionType(t *testing.T) {
	cli := &fakeCLI{
		auth:  []byte(`{"loggedIn":true,"authMethod":"claude.ai","email":"a@example.com","subscriptionType":"pro"}`),
		usage: fixture(t, "usage_weekly.jsonl"),
	}
	p, sidecar, _ := newTestPoller(t, cli)
	p.Cycle(context.Background())
	if len(sidecar.bodies) != 1 {
		t.Fatalf("posted %d reports, want 1", len(sidecar.bodies))
	}
	got, err := subscriptionlimits.ParseReport(sidecar.bodies[0])
	if err != nil {
		t.Fatal(err)
	}
	if got.Account.Plan != "Pro" {
		t.Fatalf("plan = %q, want Pro", got.Account.Plan)
	}
}

func TestCyclePostsNothingAndLogsOnce(t *testing.T) {
	subscription := "auth_subscription.json"
	tests := []struct {
		name          string
		auth          []byte
		authFixture   string
		authErr       error
		usageFixture  string
		usage         []byte
		usageErr      error
		wantUsageCall bool
		wantLog       string
	}{
		{name: "API key sign-in", authFixture: "auth_api_key.json", wantLog: "not signed in to a claude.ai subscription"},
		{name: "signed out", authFixture: "auth_signed_out.json", authErr: errors.New("exit status 1"), wantLog: "not signed in to a claude.ai subscription"},
		{name: "subscription without an email", auth: []byte(`{"loggedIn":true,"authMethod":"claude.ai","email":"  ","planTier":"max_20x"}`), wantLog: "names no account"},
		{name: "auth status fails", authErr: errors.New("exit status 127"), wantLog: "reading the sign-in status failed"},
		{name: "auth status is not JSON", auth: []byte("Not logged in\n"), wantLog: "not readable JSON"},
		{name: "no usage report", authFixture: subscription, usageFixture: "usage_no_report.jsonl", wantUsageCall: true, wantLog: "returned no usage report"},
		{name: "usage call fails", authFixture: subscription, usageErr: errors.New("timed out: context deadline exceeded"), wantUsageCall: true, wantLog: "usage report call failed"},
		{name: "usage output is not JSON lines", authFixture: subscription, usage: []byte("error: unknown option\n"), wantUsageCall: true, wantLog: "returned no usage report"},
		{name: "report without rate limits", authFixture: subscription, usage: []byte(`{"type":"assistant","usage_report":{"session":{}}}` + "\n"), wantUsageCall: true, wantLog: "returned no usage report"},
		{name: "report with an empty limit list", authFixture: subscription, usage: []byte(`{"type":"assistant","usage_report":{"rate_limits":{"limits":[]}}}` + "\n"), wantUsageCall: true, wantLog: "lists no limits"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cli := &fakeCLI{auth: tc.auth, authErr: tc.authErr, usage: tc.usage, usageErr: tc.usageErr}
			if tc.authFixture != "" {
				cli.auth = fixture(t, tc.authFixture)
			}
			if tc.usageFixture != "" {
				cli.usage = fixture(t, tc.usageFixture)
			}
			p, sidecar, logs := newTestPoller(t, cli)

			for i := 0; i < 3; i++ {
				if delay := p.Cycle(context.Background()); delay != p.Interval {
					t.Fatalf("cycle %d: next delay = %s, want the interval", i, delay)
				}
			}
			if len(sidecar.bodies) != 0 {
				t.Fatalf("posted %d reports, want none", len(sidecar.bodies))
			}
			if len(*logs) != 1 || !strings.Contains((*logs)[0], tc.wantLog) {
				t.Fatalf("logs over three cycles = %q, want one line containing %q", *logs, tc.wantLog)
			}
			usageCalls := 0
			for _, call := range cli.calls {
				if call[0] != "auth" {
					usageCalls++
				}
			}
			if tc.wantUsageCall != (usageCalls > 0) {
				t.Fatalf("usage calls = %d, want called=%v", usageCalls, tc.wantUsageCall)
			}
		})
	}
}

func TestLogsNeverContainTheEmailOrTheCommandOutput(t *testing.T) {
	cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
	p, _, logs := newTestPoller(t, cli, http.StatusNoContent, http.StatusBadGateway, http.StatusBadRequest, http.StatusNoContent)
	for i := 0; i < 4; i++ {
		p.Cycle(context.Background())
	}
	// Then walk through the read-side states too.
	cli.usage = fixture(t, "usage_no_report.jsonl")
	p.Cycle(context.Background())
	cli.usageErr = errors.New("exit status 1")
	cli.usage = nil
	p.Cycle(context.Background())

	if len(*logs) < 5 {
		t.Fatalf("expected a log line per state change, got %q", *logs)
	}
	for _, line := range *logs {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "example.com") || strings.Contains(lower, "operator@") {
			t.Fatalf("log line contains the account email: %q", line)
		}
		if strings.Contains(line, "usage_report") || strings.Contains(line, "resets_at") || strings.Contains(line, "{") {
			t.Fatalf("log line contains command output: %q", line)
		}
		if len(line) > 300 {
			t.Fatalf("log line is %d bytes: %q", len(line), line)
		}
	}
}

func TestSidecarRefusalBackOff(t *testing.T) {
	cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
	p, sidecar, logs := newTestPoller(t, cli, http.StatusBadGateway)

	// Two 502s could be a control-plane restart: keep the normal interval.
	// From the third, double each time up to an hour.
	want := []time.Duration{
		5 * time.Minute, 5 * time.Minute,
		10 * time.Minute, 20 * time.Minute, 40 * time.Minute,
		time.Hour, time.Hour,
	}
	for i, wantDelay := range want {
		if got := p.Cycle(context.Background()); got != wantDelay {
			t.Fatalf("after %d consecutive 502s: next delay = %s, want %s", i+1, got, wantDelay)
		}
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "502") {
		t.Fatalf("logs = %q, want one line about the 502", *logs)
	}

	// The control plane accepts again: back to the interval, counters reset.
	sidecar.mu.Lock()
	sidecar.statuses = []int{http.StatusNoContent}
	sidecar.mu.Unlock()
	if got := p.Cycle(context.Background()); got != p.Interval {
		t.Fatalf("after success: next delay = %s, want the interval", got)
	}
	sidecar.mu.Lock()
	sidecar.statuses = []int{http.StatusBadGateway}
	sidecar.mu.Unlock()
	if got := p.Cycle(context.Background()); got != p.Interval {
		t.Fatalf("first 502 after a success: next delay = %s, want the interval", got)
	}
}

func TestSidecarUnreachableRetriesSoonerAFewTimes(t *testing.T) {
	cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
	p, _, logs := newTestPoller(t, cli)
	// A sidecar that is not listening yet (boot) or has gone away.
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	p.SidecarURL = closed.URL

	want := []time.Duration{time.Minute, time.Minute, time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, wantDelay := range want {
		if got := p.Cycle(context.Background()); got != wantDelay {
			t.Fatalf("failure %d: next delay = %s, want %s", i+1, got, wantDelay)
		}
	}
	// One line for the consent check falling back to the env, one for the
	// failed post; neither repeats.
	if len(*logs) != 2 || !strings.Contains((*logs)[0], "could not ask") || !strings.Contains((*logs)[1], "posting to the status sidecar failed") {
		t.Fatalf("logs = %q, want one fallback line and one post-failure line", *logs)
	}
}

// TestConsentCheckGatesEveryCycle covers the per-cycle question to the
// sidecar: the control plane's answer wins, and the boot-time env decides
// only when there is no usable answer.
func TestConsentCheckGatesEveryCycle(t *testing.T) {
	tests := []struct {
		name        string
		checkStatus int
		checkBody   string
		envEnabled  bool
		wantRun     bool
		wantLog     string // "" means no consent log line at all
	}{
		{name: "enabled", checkBody: `{"enabled":true}`, envEnabled: true, wantRun: true},
		{name: "enabled wins over env off", checkBody: `{"enabled":true}`, envEnabled: false, wantRun: true},
		{name: "disabled", checkBody: `{"enabled":false}`, envEnabled: true, wantLog: "collection is off for this agent"},
		{name: "502 and env off", checkStatus: http.StatusBadGateway, envEnabled: false, wantLog: "not polling, as KYBER_SUBSCRIPTION_USAGE is off"},
		{name: "502 and env unset", checkStatus: http.StatusBadGateway, envEnabled: true, wantRun: true, wantLog: "polling, as KYBER_SUBSCRIPTION_USAGE is not off"},
		{name: "404 from an older sidecar and env unset", checkStatus: http.StatusNotFound, envEnabled: true, wantRun: true, wantLog: "answered 404"},
		{name: "405 from an older sidecar and env off", checkStatus: http.StatusMethodNotAllowed, envEnabled: false, wantLog: "answered 405"},
		{name: "unparseable body and env off", checkBody: "not json", envEnabled: false, wantLog: "not readable"},
		{name: "body without the field and env unset", checkBody: `{}`, envEnabled: true, wantRun: true, wantLog: "not readable"},
		{name: "non-boolean field and env off", checkBody: `{"enabled":"yes"}`, envEnabled: false, wantLog: "not readable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
			p, sidecar, logs := newTestPoller(t, cli)
			p.EnvEnabled = tc.envEnabled
			sidecar.setCheck(tc.checkStatus, tc.checkBody)

			const cycles = 3
			for i := 0; i < cycles; i++ {
				if delay := p.Cycle(context.Background()); delay != p.Interval {
					t.Fatalf("cycle %d: next delay = %s, want the interval", i, delay)
				}
			}
			if sidecar.checks != cycles {
				t.Fatalf("consent checks = %d, want one per cycle (%d)", sidecar.checks, cycles)
			}
			if tc.wantRun {
				if len(cli.calls) != 2*cycles || len(sidecar.bodies) != cycles {
					t.Fatalf("CLI calls = %d, posts = %d; want %d and %d", len(cli.calls), len(sidecar.bodies), 2*cycles, cycles)
				}
			} else if len(cli.calls) != 0 || len(sidecar.bodies) != 0 {
				t.Fatalf("a skipped cycle ran the CLI %d times and posted %d reports; want neither", len(cli.calls), len(sidecar.bodies))
			}
			var consentLogs []string
			for _, line := range *logs {
				if !strings.HasPrefix(line, "reporting subscription limits") {
					consentLogs = append(consentLogs, line)
				}
			}
			if tc.wantLog == "" {
				if len(consentLogs) != 0 {
					t.Fatalf("unexpected log lines: %q", consentLogs)
				}
				return
			}
			if len(consentLogs) != 1 || !strings.Contains(consentLogs[0], tc.wantLog) {
				t.Fatalf("logs over %d cycles = %q, want one line containing %q", cycles, consentLogs, tc.wantLog)
			}
		})
	}
}

func TestConsentCheckUnreachableFallsBackToEnv(t *testing.T) {
	for _, envEnabled := range []bool{false, true} {
		cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
		p, _, _ := newTestPoller(t, cli)
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		p.SidecarURL = closed.URL
		p.EnvEnabled = envEnabled
		p.Cycle(context.Background())
		if ran := len(cli.calls) > 0; ran != envEnabled {
			t.Fatalf("env enabled=%v: CLI ran=%v", envEnabled, ran)
		}
	}
}

// TestOptOutAndBackInWithoutRestart walks one poller through on -> off -> on.
// While off, the fake CLI must never be invoked; turning collection back on
// resumes on the very next cycle.
func TestOptOutAndBackInWithoutRestart(t *testing.T) {
	cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
	p, sidecar, logs := newTestPoller(t, cli)
	// Booted while opted out: the env says off too.
	p.EnvEnabled = false
	sidecar.setCheck(0, `{"enabled":false}`)
	for i := 0; i < 3; i++ {
		if delay := p.Cycle(context.Background()); delay != p.Interval {
			t.Fatalf("off cycle %d: next delay = %s, want the interval (no back-off growth)", i, delay)
		}
	}
	if len(cli.calls) != 0 || len(sidecar.bodies) != 0 {
		t.Fatalf("while off: CLI calls = %q, posts = %d; want none", cli.calls, len(sidecar.bodies))
	}

	sidecar.setCheck(0, `{"enabled":true}`)
	p.Cycle(context.Background())
	if len(cli.calls) != 2 || len(sidecar.bodies) != 1 {
		t.Fatalf("after opting in: CLI calls = %d, posts = %d; want 2 and 1", len(cli.calls), len(sidecar.bodies))
	}

	sidecar.setCheck(0, `{"enabled":false}`)
	p.Cycle(context.Background())
	p.Cycle(context.Background())
	if len(cli.calls) != 2 || len(sidecar.bodies) != 1 {
		t.Fatalf("after opting out again: CLI calls = %d, posts = %d; want still 2 and 1", len(cli.calls), len(sidecar.bodies))
	}

	want := []string{"collection is off", "collection is on", "reporting subscription limits", "collection is off"}
	if len(*logs) != len(want) {
		t.Fatalf("logs = %q, want %d lines", *logs, len(want))
	}
	for i, fragment := range want {
		if !strings.Contains((*logs)[i], fragment) {
			t.Fatalf("log %d = %q, want it to contain %q", i, (*logs)[i], fragment)
		}
	}
}

// TestOptOutClearsRefusalBackOff: a pod that was being refused (502 on POST)
// and is then told collection is off waits the normal interval, and starts
// without back-off when collection returns.
func TestOptOutClearsRefusalBackOff(t *testing.T) {
	cli := &fakeCLI{auth: fixture(t, "auth_subscription.json"), usage: fixture(t, "usage_weekly.jsonl")}
	p, sidecar, _ := newTestPoller(t, cli, http.StatusBadGateway)
	var delay time.Duration
	for i := 0; i < 4; i++ {
		delay = p.Cycle(context.Background())
	}
	if delay != 4*p.Interval {
		t.Fatalf("after four 502s: delay = %s, want a grown back-off of %s", delay, 4*p.Interval)
	}
	sidecar.setCheck(0, `{"enabled":false}`)
	if delay := p.Cycle(context.Background()); delay != p.Interval {
		t.Fatalf("off cycle: delay = %s, want the interval", delay)
	}
	// The refusal count is gone: the first 502 after opting back in waits
	// the plain interval again.
	sidecar.setCheck(0, `{"enabled":true}`)
	if delay := p.Cycle(context.Background()); delay != p.Interval {
		t.Fatalf("first 502 after opting back in: delay = %s, want the interval", delay)
	}
}

func TestCollectionEnabled(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{"", true}, // unset: an older control plane sets nothing
		{"on", true},
		{"off", false},
		{"OFF", false},
		{" off\n", false},
		{"false", true}, // only the contract's "off" disables
		{"0", true},
	}
	for _, tc := range tests {
		if got := collector.EnabledFromEnv(tc.value); got != tc.want {
			t.Errorf("collector.EnabledFromEnv(%q) = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func TestParseUsageLimitsIgnoresOtherLines(t *testing.T) {
	limits, err := parseUsageLimits(fixture(t, "usage_weekly.jsonl"))
	if err != nil || len(limits) != 2 {
		t.Fatalf("limits=%d err=%v, want 2 limits", len(limits), err)
	}
	if _, err := parseUsageLimits(nil); !errors.Is(err, errNoReport) {
		t.Fatalf("empty output: err=%v, want errNoReport", err)
	}
	// A user message that merely mentions the key is not a report.
	if _, err := parseUsageLimits([]byte(`{"type":"user","text":"\"usage_report\""}` + "\n")); !errors.Is(err, errNoReport) {
		t.Fatalf("mention only: err=%v, want errNoReport", err)
	}
}

func TestMapLimitsBounds(t *testing.T) {
	var raw []json.RawMessage
	for i := 0; i < subscriptionlimits.MaxLimits+5; i++ {
		raw = append(raw, json.RawMessage(fmt.Sprintf(`{"kind":"extra_%d","percent":1}`, i)))
	}
	if got := len(mapLimits(raw)); got != subscriptionlimits.MaxLimits {
		t.Fatalf("mapped %d limits, want the cap %d", got, subscriptionlimits.MaxLimits)
	}
	long := strings.Repeat("é", subscriptionlimits.MaxScopeLength)
	limits := mapLimits([]json.RawMessage{json.RawMessage(`{"kind":"weekly_scoped","percent":1,"scope":{"model":{"display_name":"` + long + `"}}}`)})
	if len(limits) != 1 || len(limits[0].Scope) > subscriptionlimits.MaxScopeLength || !strings.HasPrefix(long, limits[0].Scope) {
		t.Fatalf("scope not truncated on a character boundary: %d bytes", len(limits[0].Scope))
	}
}

// TestExecRunnerRunsTheFakeCLI drives the real exec path against a fake
// `claude` executable: argv, working directory, closed stdin, discarded
// stderr, and the kill on timeout.
func TestExecRunnerRunsTheFakeCLI(t *testing.T) {
	bin := t.TempDir()
	work := t.TempDir()
	record := filepath.Join(bin, "record.txt")
	script := `#!/bin/sh
{
  printf 'args=%s\n' "$*"
  printf 'cwd=%s\n' "$(pwd)"
  if read -r line; then printf 'stdin=open\n'; else printf 'stdin=eof\n'; fi
} >> "` + record + `"
echo "noise on stderr" >&2
if [ "$1" = "auth" ]; then
  cat "` + mustAbs(t, "testdata/auth_subscription.json") + `"
  exit 0
fi
if [ "${FAKE_CLAUDE_HANG:-}" = "1" ]; then
  sleep 30 &
  wait
fi
cat "` + mustAbs(t, "testdata/usage_weekly.jsonl") + `"
`
	fake := filepath.Join(bin, "claude")
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cli := &fakeCLI{}
	p, sidecar, _ := newTestPoller(t, cli)
	p.run = execRunner(fake)
	p.workDir = work
	if delay := p.Cycle(context.Background()); delay != p.Interval {
		t.Fatalf("next delay = %s", delay)
	}
	if len(sidecar.bodies) != 1 {
		t.Fatalf("posted %d reports, want 1", len(sidecar.bodies))
	}
	if bytes.Contains(sidecar.bodies[0], []byte("noise")) {
		t.Fatal("stderr leaked into the report")
	}
	recorded, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	resolvedWork, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	want := "args=auth status\ncwd=" + resolvedWork + "\nstdin=eof\n" +
		"args=-p /usage --output-format stream-json --verbose --max-turns 1 --no-session-persistence --setting-sources= --strict-mcp-config\ncwd=" + resolvedWork + "\nstdin=eof\n"
	if string(recorded) != want {
		t.Fatalf("fake CLI saw\n%s\nwant\n%s", recorded, want)
	}

	// A hung CLI is killed with its children when the deadline passes.
	t.Setenv("FAKE_CLAUDE_HANG", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	out, err := execRunner(fake)(ctx, work, usageArgs...)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if len(out) != 0 {
		t.Fatalf("a timed-out call returned %d bytes", len(out))
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestCappedBufferKeepsOnlyTheLimit(t *testing.T) {
	b := &cappedBuffer{limit: 5}
	for _, chunk := range []string{"abc", "defg", "hij"} {
		if n, err := b.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", chunk, n, err)
		}
	}
	if got := b.String(); got != "abcde" {
		t.Fatalf("buffer = %q, want abcde", got)
	}
}

func TestDisplayPlan(t *testing.T) {
	for in, want := range map[string]string{"max_20x": "Max 20x", "pro": "Pro", "max": "Max", "": "", "team-premium": "Team premium"} {
		if got := collector.DisplayPlan(in); got != want {
			t.Errorf("collector.DisplayPlan(%q) = %q, want %q", in, got, want)
		}
	}
}
