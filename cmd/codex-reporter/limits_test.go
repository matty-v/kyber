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

// The fixtures under testdata are the `result` objects of account/read and
// account/rateLimits/read captured from a ChatGPT-signed-in Codex 0.171.0
// agent (sanitized). rate_limits_weekly_only.json and account_chatgpt.json
// are the capture itself; the others vary its windows and limit ids.
const (
	fixtureEmail  = "operator@example.com"
	weeklyReset   = "2026-12-27T00:00:07Z"
	sessionReset  = "2026-12-20T21:00:00Z"
	dailyReset    = "2026-12-21T00:00:00Z"
	authRequired  = `{"code":-32600,"message":"codex account authentication required to read rate limits"}`
	limitsMethod  = "account/rateLimits/read"
	accountMethod = "account/read"
)

func limitsFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	return data
}

// fakeAppServer is the exec seam: it answers the two account calls from
// fixtures and records every start and call, so no test starts the real CLI.
type fakeAppServer struct {
	account, limits       []byte
	accountErr, limitsErr string // a JSON-RPC error object
	startErr              error
	callErr               map[string]error

	starts, closes int
	methods        []string
	params         []any
}

func (f *fakeAppServer) start(context.Context) (appServerSession, error) {
	f.starts++
	if f.startErr != nil {
		return nil, f.startErr
	}
	return f, nil
}

func (f *fakeAppServer) call(method string, params any) (json.RawMessage, *rpcError, error) {
	f.methods = append(f.methods, method)
	f.params = append(f.params, params)
	if err := f.callErr[method]; err != nil {
		return nil, nil, err
	}
	result, failure := f.account, f.accountErr
	if method == limitsMethod {
		result, failure = f.limits, f.limitsErr
	}
	if failure != "" {
		rpcErr := &rpcError{raw: json.RawMessage(failure)}
		_ = json.Unmarshal(rpcErr.raw, rpcErr)
		return nil, rpcErr, nil
	}
	return result, nil, nil
}

func (f *fakeAppServer) close() { f.closes++ }

// limitsSidecar answers the per-cycle consent GET and records posted bodies.
type limitsSidecar struct {
	mu          sync.Mutex
	statuses    []int
	bodies      [][]byte
	paths       []string
	checkStatus int
	checkBody   string
	checks      int
}

func (s *limitsSidecar) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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

func (s *limitsSidecar) setCheck(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checkStatus, s.checkBody = status, body
}

func newLimitsCollector(t *testing.T, start appServerStarter, statuses ...int) (*collector.Collector, *limitsSidecar, *[]string) {
	t.Helper()
	sidecar := &limitsSidecar{statuses: statuses}
	srv := httptest.NewServer(sidecar)
	t.Cleanup(srv.Close)
	var logs []string
	reader := &limitsReader{start: start}
	c := collector.New(collector.Config{Interval: 5 * time.Minute, SidecarURL: srv.URL, EnvEnabled: true}, reader.read,
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	c.Client = srv.Client()
	return c, sidecar, &logs
}

func signedIn(t *testing.T, limits string) *fakeAppServer {
	t.Helper()
	return &fakeAppServer{account: limitsFixture(t, "account_chatgpt.json"), limits: limitsFixture(t, limits)}
}

func limitsAt(t *testing.T, value string) *time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return &parsed
}

func TestLimitsCycleMapsRateLimits(t *testing.T) {
	tests := []struct {
		name   string
		limits string
		want   []subscriptionlimits.Limit
	}{
		{
			// The live capture: the weekly window sits in `primary` and
			// `secondary` is null, so position must not decide the kind.
			name:   "weekly-only plan reports its weekly window as primary",
			limits: "rate_limits_weekly_only.json",
			want: []subscriptionlimits.Limit{
				{Kind: subscriptionlimits.KindWeekly, PercentUsed: 1, ResetsAt: limitsAt(t, weeklyReset), WindowMinutes: 10080},
			},
		},
		{
			name:   "session and weekly",
			limits: "rate_limits_session_weekly.json",
			want: []subscriptionlimits.Limit{
				{Kind: subscriptionlimits.KindSession, PercentUsed: 42, ResetsAt: limitsAt(t, sessionReset), WindowMinutes: 300},
				{Kind: subscriptionlimits.KindWeekly, PercentUsed: 17, ResetsAt: limitsAt(t, weeklyReset), WindowMinutes: 10080},
			},
		},
		{
			name:   "a null window duration and an unknown one",
			limits: "rate_limits_null_window.json",
			want: []subscriptionlimits.Limit{
				// No duration and no reset time: neither is invented.
				{Kind: subscriptionlimits.KindOther, Scope: "unknown window", PercentUsed: 9},
				{Kind: subscriptionlimits.KindOther, Scope: "1440 min", PercentUsed: 63, ResetsAt: limitsAt(t, dailyReset), WindowMinutes: 1440},
			},
		},
		{
			name:   "extra limit ids beside the default bucket",
			limits: "rate_limits_extra_limit.json",
			want: []subscriptionlimits.Limit{
				// The default bucket once, although rateLimitsByLimitId repeats it.
				{Kind: subscriptionlimits.KindWeekly, PercentUsed: 1, ResetsAt: limitsAt(t, weeklyReset), WindowMinutes: 10080},
				// No limitName: scoped by the limit id.
				{Kind: subscriptionlimits.KindWeekly, Scope: "codex_review", PercentUsed: 5, WindowMinutes: 10080},
				{Kind: subscriptionlimits.KindOther, Scope: "codex_review: 1440 min", PercentUsed: 12, ResetsAt: limitsAt(t, dailyReset), WindowMinutes: 1440},
				// A limitName: scoped by the name.
				{Kind: subscriptionlimits.KindSession, Scope: "GPT-5.6-Sol", PercentUsed: 71, ResetsAt: limitsAt(t, sessionReset), WindowMinutes: 300},
				{Kind: subscriptionlimits.KindWeekly, Scope: "GPT-5.6-Sol", PercentUsed: 88, ResetsAt: limitsAt(t, weeklyReset), WindowMinutes: 10080},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := signedIn(t, tc.limits)
			c, sidecar, _ := newLimitsCollector(t, server.start)

			if delay := c.Cycle(context.Background()); delay != c.Interval {
				t.Fatalf("next delay = %s, want the interval", delay)
			}
			if len(sidecar.bodies) != 1 || sidecar.paths[0] != "POST /subscription-limits" {
				t.Fatalf("posts = %q, want one to /subscription-limits", sidecar.paths)
			}
			// The control plane's own parser must accept exactly what was sent.
			got, err := subscriptionlimits.ParseReport(sidecar.bodies[0])
			if err != nil {
				t.Fatalf("control plane would refuse the report: %v", err)
			}
			want := subscriptionlimits.Report{
				Provider: subscriptionlimits.ProviderOpenAI,
				Account:  subscriptionlimits.Account{Email: fixtureEmail, Plan: "Prolite"},
				Limits:   tc.want,
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("report mismatch\n got: %+v\nwant: %+v", got, want)
			}
			// Only provider, account email + plan and the limits leave the pod.
			for _, forbidden := range []string{"credits", "Credit", "accountId", "userId", "user-EXAMPLE", "00000000", "balance", "workspace", "chatgpt"} {
				if bytes.Contains(sidecar.bodies[0], []byte(forbidden)) {
					t.Fatalf("posted body contains %q: %s", forbidden, sidecar.bodies[0])
				}
			}
			if !reflect.DeepEqual(server.methods, []string{accountMethod, limitsMethod}) {
				t.Fatalf("calls = %q", server.methods)
			}
			if !reflect.DeepEqual(server.params[0], map[string]any{"refreshToken": false}) || server.params[1] != nil {
				t.Fatalf("params = %#v, want account/read without a token refresh and no rate-limits params", server.params)
			}
			if server.starts != 1 || server.closes != 1 {
				t.Fatalf("starts = %d, closes = %d; want one short-lived app-server", server.starts, server.closes)
			}
		})
	}
}

func TestLimitsCyclePostsNothingAndLogsOnce(t *testing.T) {
	chatgpt := "account_chatgpt.json"
	weekly := "rate_limits_weekly_only.json"
	tests := []struct {
		name           string
		accountFixture string
		account        string
		accountErr     string
		limitsFixture  string
		limits         string
		limitsErr      string
		startErr       error
		callErr        map[string]error
		wantLimitsCall bool
		wantLog        string
	}{
		{name: "API-key login", accountFixture: "account_api_key.json", limitsFixture: weekly, wantLog: "not signed in to Codex with a ChatGPT subscription"},
		{name: "null account", accountFixture: "account_signed_out.json", limitsFixture: weekly, wantLog: "not signed in to Codex with a ChatGPT subscription"},
		{name: "ChatGPT account without an email", account: `{"account":{"type":"chatgpt","email":"  ","planType":"pro"}}`, limitsFixture: weekly, wantLog: "names no email"},
		{name: "ChatGPT account with a null email", account: `{"account":{"type":"chatgpt","email":null,"planType":"pro"}}`, limitsFixture: weekly, wantLog: "names no email"},
		{name: "account call refused", accountErr: `{"code":-32601,"message":"method not found"}`, wantLog: "refused the account call (code -32601)"},
		{name: "account answer unreadable", account: `[1,2]`, wantLog: "account answer was not readable"},
		{name: "account call fails", callErr: map[string]error{accountMethod: errors.New("the app-server exchange timed out")}, wantLog: "reading the Codex account failed"},
		{name: "app-server does not start", startErr: errors.New("starting app-server: executable file not found"), wantLog: "starting the Codex app-server failed"},
		{name: "authentication required", accountFixture: chatgpt, limitsErr: authRequired, wantLimitsCall: true, wantLog: "refused the rate-limits call (code -32600)"},
		{name: "any other JSON-RPC error", accountFixture: chatgpt, limitsErr: `{"code":-32603,"message":"internal error"}`, wantLimitsCall: true, wantLog: "refused the rate-limits call (code -32603)"},
		{name: "usageUnavailable as an error", accountFixture: chatgpt, limitsErr: `{"code":-32000,"message":"usage unavailable","data":{"type":"usageUnavailable"}}`, wantLimitsCall: true, wantLog: "usage as unavailable"},
		{name: "usageUnavailable in a result without limits", accountFixture: chatgpt, limits: `{"rateLimits":null,"rateLimitsByLimitId":null,"status":"usageUnavailable"}`, wantLimitsCall: true, wantLog: "usage as unavailable"},
		{name: "rate-limits call fails", accountFixture: chatgpt, callErr: map[string]error{limitsMethod: errors.New("the app-server closed before answering")}, wantLimitsCall: true, wantLog: "reading the Codex rate limits failed"},
		{name: "rate-limits answer unreadable", accountFixture: chatgpt, limits: `"nope"`, wantLimitsCall: true, wantLog: "rate-limits answer was not readable"},
		{name: "no limits at all", accountFixture: chatgpt, limits: `{"rateLimits":null}`, wantLimitsCall: true, wantLog: "no rate-limit windows"},
		{name: "a bucket with no windows", accountFixture: chatgpt, limits: `{"rateLimits":{"limitId":"codex","primary":null,"secondary":null}}`, wantLimitsCall: true, wantLog: "no rate-limit windows"},
		{name: "windows without a percentage", accountFixture: chatgpt, limits: `{"rateLimits":{"limitId":"codex","primary":{"windowDurationMins":300},"secondary":"soon"}}`, wantLimitsCall: true, wantLog: "no rate-limit windows"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := &fakeAppServer{
				account: []byte(tc.account), accountErr: tc.accountErr,
				limits: []byte(tc.limits), limitsErr: tc.limitsErr,
				startErr: tc.startErr, callErr: tc.callErr,
			}
			if tc.accountFixture != "" {
				server.account = limitsFixture(t, tc.accountFixture)
			}
			if tc.limitsFixture != "" {
				server.limits = limitsFixture(t, tc.limitsFixture)
			}
			c, sidecar, logs := newLimitsCollector(t, server.start)

			for i := 0; i < 3; i++ {
				if delay := c.Cycle(context.Background()); delay != c.Interval {
					t.Fatalf("cycle %d: next delay = %s, want the interval", i, delay)
				}
			}
			if len(sidecar.bodies) != 0 {
				t.Fatalf("posted %d reports, want none", len(sidecar.bodies))
			}
			if len(*logs) != 1 || !strings.Contains((*logs)[0], tc.wantLog) {
				t.Fatalf("logs over three cycles = %q, want one line containing %q", *logs, tc.wantLog)
			}
			limitsCalls := 0
			for _, method := range server.methods {
				if method == limitsMethod {
					limitsCalls++
				}
			}
			if tc.wantLimitsCall != (limitsCalls > 0) {
				t.Fatalf("rate-limits calls = %d, want called=%v", limitsCalls, tc.wantLimitsCall)
			}
			wantCloses := server.starts
			if tc.startErr != nil {
				wantCloses = 0
			}
			if server.starts != 3 || server.closes != wantCloses {
				t.Fatalf("starts = %d, closes = %d; every started app-server must be closed", server.starts, server.closes)
			}
		})
	}
}

// The plan label comes from account/read; the rate-limit snapshot's planType
// is the fallback.
func TestLimitsPlanLabel(t *testing.T) {
	for account, want := range map[string]string{
		`{"account":{"type":"chatgpt","email":"a@example.com","planType":"pro"}}`:       "Pro",
		`{"account":{"type":"chatgpt","email":"a@example.com","planType":"plus"}}`:      "Plus",
		`{"account":{"type":"chatgpt","email":"a@example.com","planType":"team_plus"}}`: "Team plus",
		`{"account":{"type":"chatgpt","email":"a@example.com","planType":null}}`:        "Prolite",
		`{"account":{"type":"chatgpt","email":"a@example.com","workspaceName":"Acme"}}`: "Prolite",
		`{"account":{"type":"chatgpt","email":" A@Example.com ","planType":"prolite"}}`: "Prolite",
	} {
		server := &fakeAppServer{account: []byte(account), limits: limitsFixture(t, "rate_limits_weekly_only.json")}
		c, sidecar, _ := newLimitsCollector(t, server.start)
		c.Cycle(context.Background())
		if len(sidecar.bodies) != 1 {
			t.Fatalf("%s: posted %d reports, want 1", account, len(sidecar.bodies))
		}
		got, err := subscriptionlimits.ParseReport(sidecar.bodies[0])
		if err != nil {
			t.Fatal(err)
		}
		if got.Account.Plan != want || got.Account.Email != "a@example.com" {
			t.Fatalf("%s: account = %+v, want plan %q", account, got.Account, want)
		}
	}
}

// TestLimitsConsentCheckComesBeforeAnyCodexExec covers the per-cycle question
// to the sidecar: while collection is off no app-server is started at all.
func TestLimitsConsentCheckComesBeforeAnyCodexExec(t *testing.T) {
	tests := []struct {
		name        string
		checkStatus int
		checkBody   string
		envEnabled  bool
		wantRun     bool
		wantLog     string
	}{
		{name: "enabled", checkBody: `{"enabled":true}`, envEnabled: true, wantRun: true},
		{name: "enabled wins over env off", checkBody: `{"enabled":true}`, envEnabled: false, wantRun: true},
		{name: "opted out", checkBody: `{"enabled":false}`, envEnabled: true, wantLog: "collection is off for this agent"},
		{name: "check unavailable and env off", checkStatus: http.StatusBadGateway, envEnabled: false, wantLog: "not polling, as KYBER_SUBSCRIPTION_USAGE is off"},
		{name: "check unavailable and env unset", checkStatus: http.StatusBadGateway, envEnabled: true, wantRun: true, wantLog: "polling, as KYBER_SUBSCRIPTION_USAGE is not off"},
		{name: "older sidecar and env off", checkStatus: http.StatusMethodNotAllowed, envEnabled: false, wantLog: "answered 405"},
		{name: "unreadable answer and env unset", checkBody: `{}`, envEnabled: true, wantRun: true, wantLog: "not readable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := signedIn(t, "rate_limits_weekly_only.json")
			c, sidecar, logs := newLimitsCollector(t, server.start)
			c.EnvEnabled = tc.envEnabled
			sidecar.setCheck(tc.checkStatus, tc.checkBody)

			const cycles = 3
			for i := 0; i < cycles; i++ {
				if delay := c.Cycle(context.Background()); delay != c.Interval {
					t.Fatalf("cycle %d: next delay = %s, want the interval", i, delay)
				}
			}
			if sidecar.checks != cycles {
				t.Fatalf("consent checks = %d, want one per cycle", sidecar.checks)
			}
			if tc.wantRun {
				if server.starts != cycles || len(sidecar.bodies) != cycles {
					t.Fatalf("app-server starts = %d, posts = %d; want %d of each", server.starts, len(sidecar.bodies), cycles)
				}
			} else if server.starts != 0 || len(server.methods) != 0 || len(sidecar.bodies) != 0 {
				t.Fatalf("a skipped cycle started codex %d times, made %d calls and posted %d reports; want none", server.starts, len(server.methods), len(sidecar.bodies))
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
				t.Fatalf("logs = %q, want one line containing %q", consentLogs, tc.wantLog)
			}
		})
	}
}

func TestLimitsConsentCheckUnreachableFallsBackToEnv(t *testing.T) {
	for _, envEnabled := range []bool{false, true} {
		server := signedIn(t, "rate_limits_weekly_only.json")
		c, _, _ := newLimitsCollector(t, server.start)
		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()
		c.SidecarURL = closed.URL
		c.EnvEnabled = envEnabled
		c.Cycle(context.Background())
		if ran := server.starts > 0; ran != envEnabled {
			t.Fatalf("env enabled=%v: codex ran=%v", envEnabled, ran)
		}
	}
}

// TestLimitsOptOutAndBackInWithoutRestart walks one collector through
// off -> on -> off: codex is never started while off, and turning collection
// on resumes on the very next cycle.
func TestLimitsOptOutAndBackInWithoutRestart(t *testing.T) {
	server := signedIn(t, "rate_limits_weekly_only.json")
	c, sidecar, logs := newLimitsCollector(t, server.start)
	c.EnvEnabled = false
	sidecar.setCheck(0, `{"enabled":false}`)
	for i := 0; i < 3; i++ {
		if delay := c.Cycle(context.Background()); delay != c.Interval {
			t.Fatalf("off cycle %d: next delay = %s, want the interval", i, delay)
		}
	}
	if server.starts != 0 || len(sidecar.bodies) != 0 {
		t.Fatalf("while off: codex starts = %d, posts = %d; want none", server.starts, len(sidecar.bodies))
	}

	sidecar.setCheck(0, `{"enabled":true}`)
	c.Cycle(context.Background())
	if server.starts != 1 || len(sidecar.bodies) != 1 {
		t.Fatalf("after opting in: codex starts = %d, posts = %d; want 1 and 1", server.starts, len(sidecar.bodies))
	}

	sidecar.setCheck(0, `{"enabled":false}`)
	c.Cycle(context.Background())
	c.Cycle(context.Background())
	if server.starts != 1 || len(sidecar.bodies) != 1 {
		t.Fatalf("after opting out again: codex starts = %d, posts = %d; want still 1 and 1", server.starts, len(sidecar.bodies))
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

func TestLimitsSidecarRefusalBackOff(t *testing.T) {
	server := signedIn(t, "rate_limits_weekly_only.json")
	c, sidecar, logs := newLimitsCollector(t, server.start, http.StatusBadGateway)
	want := []time.Duration{
		5 * time.Minute, 5 * time.Minute,
		10 * time.Minute, 20 * time.Minute, 40 * time.Minute,
		time.Hour, time.Hour,
	}
	for i, wantDelay := range want {
		if got := c.Cycle(context.Background()); got != wantDelay {
			t.Fatalf("after %d consecutive 502s: next delay = %s, want %s", i+1, got, wantDelay)
		}
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "502") {
		t.Fatalf("logs = %q, want one line about the 502", *logs)
	}
	sidecar.mu.Lock()
	sidecar.statuses = []int{http.StatusNoContent}
	sidecar.mu.Unlock()
	if got := c.Cycle(context.Background()); got != c.Interval {
		t.Fatalf("after success: next delay = %s, want the interval", got)
	}
	sidecar.mu.Lock()
	sidecar.statuses = []int{http.StatusBadGateway}
	sidecar.mu.Unlock()
	if got := c.Cycle(context.Background()); got != c.Interval {
		t.Fatalf("first 502 after a success: next delay = %s, want the interval", got)
	}
}

func TestLimitsLogsNeverContainTheEmailOrTheRawAnswers(t *testing.T) {
	server := signedIn(t, "rate_limits_extra_limit.json")
	c, sidecar, logs := newLimitsCollector(t, server.start, http.StatusNoContent, http.StatusBadGateway, http.StatusBadRequest, http.StatusNoContent)
	for i := 0; i < 4; i++ {
		c.Cycle(context.Background())
	}
	// Then walk through the read-side and consent states too.
	server.limitsErr = authRequired
	c.Cycle(context.Background())
	server.limitsErr = `{"code":-32000,"message":"usageUnavailable for operator@example.com"}`
	c.Cycle(context.Background())
	server.limitsErr = ""
	server.limits = []byte(`{"rateLimits":null,"note":"operator@example.com"}`)
	c.Cycle(context.Background())
	server.account = limitsFixture(t, "account_api_key.json")
	c.Cycle(context.Background())
	sidecar.setCheck(0, `{"enabled":false}`)
	c.Cycle(context.Background())
	sidecar.setCheck(http.StatusBadGateway, "")
	c.Cycle(context.Background())

	if len(*logs) < 9 {
		t.Fatalf("expected a log line per state change, got %d: %q", len(*logs), *logs)
	}
	for _, line := range *logs {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "example.com") || strings.Contains(lower, "operator@") {
			t.Fatalf("log line contains the account email: %q", line)
		}
		for _, raw := range []string{"{", "usedPercent", "resetsAt", "authentication required", "user-EXAMPLE", "00000000", "RateLimitResetCredit", "prolite"} {
			if strings.Contains(line, raw) {
				t.Fatalf("log line contains part of an app-server answer (%q): %q", raw, line)
			}
		}
		if len(line) > 300 {
			t.Fatalf("log line is %d bytes: %q", len(line), line)
		}
	}
}

func TestMapRateLimitsEdges(t *testing.T) {
	decode := func(t *testing.T, raw string) rawRateLimits {
		t.Helper()
		var in rawRateLimits
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			t.Fatal(err)
		}
		return in
	}
	t.Run("default bucket only in the by-id map", func(t *testing.T) {
		limits, plan := mapRateLimits(decode(t, `{"rateLimitsByLimitId":{"codex":{"limitId":"codex","planType":"plus","primary":{"usedPercent":3,"windowDurationMins":300}}}}`))
		want := []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindSession, PercentUsed: 3, WindowMinutes: 300}}
		if !reflect.DeepEqual(limits, want) || plan != "plus" {
			t.Fatalf("limits = %+v, plan = %q", limits, plan)
		}
	})
	t.Run("a broken entry does not lose the others", func(t *testing.T) {
		limits, _ := mapRateLimits(decode(t, `{"rateLimits":{"limitId":"codex","primary":{"usedPercent":"lots"},"secondary":{"usedPercent":2.5,"windowDurationMins":10080,"resetsAt":-1}},"rateLimitsByLimitId":{"bad":7,"gone":null,"codex":{"limitId":"codex","primary":{"usedPercent":99,"windowDurationMins":300}}}}`))
		want := []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 2.5, WindowMinutes: 10080}}
		if !reflect.DeepEqual(limits, want) {
			t.Fatalf("limits = %+v, want %+v", limits, want)
		}
	})
	t.Run("an absurd window length is not a window length", func(t *testing.T) {
		limits, _ := mapRateLimits(decode(t, `{"rateLimits":{"primary":{"usedPercent":1,"windowDurationMins":99999999999}}}`))
		want := []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindOther, Scope: "unknown window", PercentUsed: 1}}
		if !reflect.DeepEqual(limits, want) {
			t.Fatalf("limits = %+v, want %+v", limits, want)
		}
	})
	t.Run("bounded count and scope length", func(t *testing.T) {
		var entries []string
		long := strings.Repeat("é", subscriptionlimits.MaxScopeLength)
		for i := 0; i < subscriptionlimits.MaxLimits; i++ {
			entries = append(entries, fmt.Sprintf(`"extra_%02d":{"limitName":%q,"primary":{"usedPercent":1,"windowDurationMins":300},"secondary":{"usedPercent":2,"windowDurationMins":10080}}`, i, long))
		}
		limits, _ := mapRateLimits(decode(t, `{"rateLimitsByLimitId":{`+strings.Join(entries, ",")+`}}`))
		if len(limits) != subscriptionlimits.MaxLimits {
			t.Fatalf("mapped %d limits, want the cap %d", len(limits), subscriptionlimits.MaxLimits)
		}
		if scope := limits[0].Scope; len(scope) > subscriptionlimits.MaxScopeLength || !strings.HasPrefix(long, scope) || scope == "" {
			t.Fatalf("scope not truncated on a character boundary: %d bytes", len(scope))
		}
	})
}

// An agent with a spec.inference override or an API key never starts the
// collector: start-codex.sh branches on the same two variables.
func TestSubscriptionSignInFollowsTheStartScriptsAuthBranches(t *testing.T) {
	tests := []struct {
		name       string
		env        map[string]string
		wantOK     bool
		wantReason string
	}{
		{name: "ChatGPT sign-in", env: map[string]string{"CODEX_AUTH_JSON": "{}"}, wantOK: true},
		{name: "nothing set", env: nil, wantOK: true},
		{name: "API key", env: map[string]string{"OPENAI_API_KEY": "sk-test"}, wantReason: "an API key"},
		{name: "custom inference endpoint", env: map[string]string{"KYBER_INFERENCE_BASE_URL": "http://llm.internal/v1", "OPENAI_API_KEY": "sk-test"}, wantReason: "a custom inference endpoint"},
	}
	for _, tc := range tests {
		ok, reason := subscriptionSignIn(func(name string) string { return tc.env[name] })
		if ok != tc.wantOK || reason != tc.wantReason {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", tc.name, ok, reason, tc.wantOK, tc.wantReason)
		}
		if strings.Contains(reason, "sk-test") || strings.Contains(reason, "llm.internal") {
			t.Errorf("%s: reason leaks a credential or endpoint: %q", tc.name, reason)
		}
	}
}

// fakeCodex writes a `codex` executable that speaks just enough of the
// app-server protocol: it records its argv and every line it is sent, emits
// noise and notifications around the answers, and answers the two account
// calls from fixture files.
func fakeCodex(t *testing.T, account, limits string) (bin, record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "record.txt")
	abs := func(name string) string {
		path, err := filepath.Abs(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	script := `#!/bin/sh
printf 'args=%s\n' "$*" >> "` + record + `"
echo "noise on stderr" >&2
if [ "${FAKE_CODEX_HANG:-}" = "1" ]; then
  sleep 30 &
  wait
fi
while IFS= read -r line; do
  printf 'in=%s\n' "$line" >> "` + record + `"
  case "$line" in
    *'"method":"initialize"'*)
      echo 'not json at all'
      echo '{"id":1,"result":{"userAgent":"fake"}}' ;;
    *'"method":"initialized"'*)
      echo '{"method":"account/rateLimits/updated","params":{"rateLimits":{"primary":{"usedPercent":99}}}}' ;;
    *'"method":"account/read"'*)
      echo '{"id":2,"method":"server/request","params":{}}'
      printf '{"id":2,"result":%s}\n' "$(tr -d '\n' < "` + abs(account) + `")" ;;
    *'"method":"account/rateLimits/read"'*)
      if [ -n "${FAKE_CODEX_LIMITS_ERROR:-}" ]; then
        printf '{"id":3,"error":%s}\n' "$FAKE_CODEX_LIMITS_ERROR"
      else
        printf '{"id":3,"result":%s}\n' "$(tr -d '\n' < "` + abs(limits) + `")"
      fi ;;
  esac
done
printf 'stdin=eof\n' >> "` + record + `"
`
	bin = filepath.Join(dir, "codex")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, record
}

// TestLimitsExchangeAgainstAFakeCodex drives the real exec path: argv, the
// handshake, both calls in order, notifications skipped, stderr discarded.
func TestLimitsExchangeAgainstAFakeCodex(t *testing.T) {
	bin, record := fakeCodex(t, "account_chatgpt.json", "rate_limits_session_weekly.json")
	c, sidecar, _ := newLimitsCollector(t, startAppServer(bin))
	if delay := c.Cycle(context.Background()); delay != c.Interval {
		t.Fatalf("next delay = %s", delay)
	}
	if len(sidecar.bodies) != 1 {
		t.Fatalf("posted %d reports, want 1", len(sidecar.bodies))
	}
	got, err := subscriptionlimits.ParseReport(sidecar.bodies[0])
	if err != nil {
		t.Fatalf("control plane would refuse the report: %v", err)
	}
	want := subscriptionlimits.Report{
		Provider: subscriptionlimits.ProviderOpenAI,
		Account:  subscriptionlimits.Account{Email: fixtureEmail, Plan: "Prolite"},
		Limits: []subscriptionlimits.Limit{
			{Kind: subscriptionlimits.KindSession, PercentUsed: 42, ResetsAt: limitsAt(t, sessionReset), WindowMinutes: 300},
			{Kind: subscriptionlimits.KindWeekly, PercentUsed: 17, ResetsAt: limitsAt(t, weeklyReset), WindowMinutes: 10080},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("report mismatch\n got: %+v\nwant: %+v", got, want)
	}
	recorded, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	wantRecord := `args=app-server --listen stdio://
in={"id":1,"method":"initialize","params":{"clientInfo":{"name":"kyber","title":"Kyber","version":"1"}}}
in={"method":"initialized","params":{}}
in={"id":2,"method":"account/read","params":{"refreshToken":false}}
in={"id":3,"method":"account/rateLimits/read"}
`
	// The process is killed on close, so the trailing stdin=eof line may or
	// may not be written; everything before it is exact.
	if trimmed := strings.TrimSuffix(string(recorded), "stdin=eof\n"); trimmed != wantRecord {
		t.Fatalf("fake codex saw\n%s\nwant\n%s", recorded, wantRecord)
	}
	// No thread, turn or session method is ever sent.
	for _, forbidden := range []string{"thread/", "turn/", "resume", "login", "logout"} {
		if strings.Contains(string(recorded), forbidden) {
			t.Fatalf("the exchange sent %q:\n%s", forbidden, recorded)
		}
	}
}

func TestLimitsExchangeErrorAndTimeoutAgainstAFakeCodex(t *testing.T) {
	bin, _ := fakeCodex(t, "account_chatgpt.json", "rate_limits_weekly_only.json")

	t.Run("JSON-RPC error on the rate limits", func(t *testing.T) {
		t.Setenv("FAKE_CODEX_LIMITS_ERROR", authRequired)
		c, sidecar, logs := newLimitsCollector(t, startAppServer(bin))
		c.Cycle(context.Background())
		if len(sidecar.bodies) != 0 {
			t.Fatalf("posted %d reports, want none", len(sidecar.bodies))
		}
		if len(*logs) != 1 || !strings.Contains((*logs)[0], "refused the rate-limits call (code -32600)") {
			t.Fatalf("logs = %q", *logs)
		}
	})

	t.Run("a hung app-server is killed at the deadline", func(t *testing.T) {
		t.Setenv("FAKE_CODEX_HANG", "1")
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		started := time.Now()
		session, err := startAppServer(bin)(ctx)
		if err == nil {
			session.close()
			t.Fatal("a hung app-server completed the handshake")
		}
		if !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v, want a timeout", err)
		}
		if elapsed := time.Since(started); elapsed > 10*time.Second {
			t.Fatalf("timeout took %s", elapsed)
		}
	})

	t.Run("a missing executable is a logged state, not a crash", func(t *testing.T) {
		c, sidecar, logs := newLimitsCollector(t, startAppServer(filepath.Join(t.TempDir(), "codex")))
		c.Cycle(context.Background())
		c.Cycle(context.Background())
		if len(sidecar.bodies) != 0 || len(*logs) != 1 || !strings.Contains((*logs)[0], "starting the Codex app-server failed") {
			t.Fatalf("posts = %d, logs = %q", len(sidecar.bodies), *logs)
		}
	})
}
