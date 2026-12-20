package collector

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// fakeSidecar answers the consent GET and records posted bodies. POSTs get
// the queued statuses (the last one repeats).
type fakeSidecar struct {
	mu          sync.Mutex
	statuses    []int
	bodies      [][]byte
	checkStatus int
	checkBody   string
	checks      int
}

func (s *fakeSidecar) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path != "/subscription-limits" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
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
	status := http.StatusNoContent
	if len(s.statuses) > 0 {
		status = s.statuses[0]
		if len(s.statuses) > 1 {
			s.statuses = s.statuses[1:]
		}
	}
	w.WriteHeader(status)
}

func (s *fakeSidecar) set(check string, statuses ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if check != "" {
		s.checkBody = check
	}
	if len(statuses) > 0 {
		s.statuses = statuses
	}
}

// fakeReader is the runtime half: a fixed report, or a fixed "nothing to
// post" state, and a count of how often it was asked.
type fakeReader struct {
	report     *subscriptionlimits.Report
	state, msg string
	reads      int
}

func (f *fakeReader) read(context.Context) (*subscriptionlimits.Report, string, string) {
	f.reads++
	return f.report, f.state, f.msg
}

func testReport() *subscriptionlimits.Report {
	return &subscriptionlimits.Report{
		Provider: subscriptionlimits.ProviderOpenAI,
		Account:  subscriptionlimits.Account{Email: "operator@example.com", Plan: "Pro"},
		Limits:   []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 12, WindowMinutes: 10080}},
	}
}

func newTestCollector(t *testing.T, reader *fakeReader, statuses ...int) (*Collector, *fakeSidecar, *[]string) {
	t.Helper()
	sidecar := &fakeSidecar{statuses: statuses}
	srv := httptest.NewServer(sidecar)
	t.Cleanup(srv.Close)
	var logs []string
	c := New(Config{Interval: 5 * time.Minute, SidecarURL: srv.URL, EnvEnabled: true}, reader.read,
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	c.Client = srv.Client()
	return c, sidecar, &logs
}

func TestCyclePostsTheReportTheControlPlaneAccepts(t *testing.T) {
	reader := &fakeReader{report: testReport()}
	c, sidecar, logs := newTestCollector(t, reader)
	for i := 0; i < 3; i++ {
		if delay := c.Cycle(context.Background()); delay != c.Interval {
			t.Fatalf("cycle %d: delay = %s, want the interval", i, delay)
		}
	}
	if len(sidecar.bodies) != 3 || sidecar.checks != 3 {
		t.Fatalf("posts = %d, checks = %d; want 3 and 3", len(sidecar.bodies), sidecar.checks)
	}
	got, err := subscriptionlimits.ParseReport(sidecar.bodies[0])
	if err != nil {
		t.Fatalf("control plane would refuse the report: %v", err)
	}
	if !reflect.DeepEqual(got, *testReport()) {
		t.Fatalf("report = %+v, want %+v", got, *testReport())
	}
	if len(*logs) != 1 || (*logs)[0] != "reporting subscription limits (1 limits)" {
		t.Fatalf("logs = %q, want one reporting line", *logs)
	}
}

func TestCycleWithNothingToPostLogsEachStateOnce(t *testing.T) {
	reader := &fakeReader{state: "no-report", msg: "nothing came back"}
	c, sidecar, logs := newTestCollector(t, reader)
	for i := 0; i < 3; i++ {
		if delay := c.Cycle(context.Background()); delay != c.Interval {
			t.Fatalf("delay = %s, want the interval", delay)
		}
	}
	reader.state, reader.msg = "not-subscription", "no subscription"
	c.Cycle(context.Background())
	c.Cycle(context.Background())
	if len(sidecar.bodies) != 0 {
		t.Fatalf("posted %d reports, want none", len(sidecar.bodies))
	}
	if want := []string{"nothing came back", "no subscription"}; !reflect.DeepEqual(*logs, want) {
		t.Fatalf("logs = %q, want %q", *logs, want)
	}
}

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
		{name: "unparseable body and env off", checkBody: "not json", envEnabled: false, wantLog: "not readable"},
		{name: "body without the field and env unset", checkBody: `{}`, envEnabled: true, wantRun: true, wantLog: "not readable"},
		{name: "non-boolean field and env off", checkBody: `{"enabled":"yes"}`, envEnabled: false, wantLog: "not readable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fakeReader{report: testReport()}
			c, sidecar, logs := newTestCollector(t, reader)
			c.EnvEnabled = tc.envEnabled
			sidecar.checkStatus, sidecar.checkBody = tc.checkStatus, tc.checkBody

			const cycles = 3
			for i := 0; i < cycles; i++ {
				if delay := c.Cycle(context.Background()); delay != c.Interval {
					t.Fatalf("cycle %d: delay = %s, want the interval", i, delay)
				}
			}
			if sidecar.checks != cycles {
				t.Fatalf("consent checks = %d, want one per cycle", sidecar.checks)
			}
			wantReads := 0
			if tc.wantRun {
				wantReads = cycles
			}
			if reader.reads != wantReads || len(sidecar.bodies) != wantReads {
				t.Fatalf("reads = %d, posts = %d; want %d of each", reader.reads, len(sidecar.bodies), wantReads)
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

func TestOptOutAndBackInWithoutRestart(t *testing.T) {
	reader := &fakeReader{report: testReport()}
	c, sidecar, logs := newTestCollector(t, reader)
	c.EnvEnabled = false
	sidecar.set(`{"enabled":false}`)
	for i := 0; i < 3; i++ {
		c.Cycle(context.Background())
	}
	if reader.reads != 0 || len(sidecar.bodies) != 0 {
		t.Fatalf("while off: reads = %d, posts = %d; want none", reader.reads, len(sidecar.bodies))
	}
	sidecar.set(`{"enabled":true}`)
	c.Cycle(context.Background())
	if reader.reads != 1 || len(sidecar.bodies) != 1 {
		t.Fatalf("after opting in: reads = %d, posts = %d; want 1 and 1", reader.reads, len(sidecar.bodies))
	}
	sidecar.set(`{"enabled":false}`)
	c.Cycle(context.Background())
	if reader.reads != 1 {
		t.Fatalf("after opting out again: reads = %d, want still 1", reader.reads)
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

func TestSidecarRefusalBackOffAndReset(t *testing.T) {
	reader := &fakeReader{report: testReport()}
	c, sidecar, logs := newTestCollector(t, reader, http.StatusBadGateway)
	want := []time.Duration{
		5 * time.Minute, 5 * time.Minute,
		10 * time.Minute, 20 * time.Minute, 40 * time.Minute,
		time.Hour, time.Hour,
	}
	for i, wantDelay := range want {
		if got := c.Cycle(context.Background()); got != wantDelay {
			t.Fatalf("after %d consecutive 502s: delay = %s, want %s", i+1, got, wantDelay)
		}
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "502") {
		t.Fatalf("logs = %q, want one line about the 502", *logs)
	}
	sidecar.set("", http.StatusNoContent)
	if got := c.Cycle(context.Background()); got != c.Interval || c.refusals != 0 || c.postFailures != 0 {
		t.Fatalf("after success: delay = %s, refusals = %d, postFailures = %d", got, c.refusals, c.postFailures)
	}
	// An opt-out also clears a grown back-off.
	sidecar.set("", http.StatusBadGateway)
	for i := 0; i < 4; i++ {
		c.Cycle(context.Background())
	}
	sidecar.set(`{"enabled":false}`)
	if got := c.Cycle(context.Background()); got != c.Interval || c.refusals != 0 {
		t.Fatalf("off cycle: delay = %s, refusals = %d; want the interval and 0", got, c.refusals)
	}
}

func TestSidecarUnreachableRetriesSoonerAFewTimes(t *testing.T) {
	reader := &fakeReader{report: testReport()}
	c, _, logs := newTestCollector(t, reader)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	c.SidecarURL = closed.URL
	want := []time.Duration{time.Minute, time.Minute, time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, wantDelay := range want {
		if got := c.Cycle(context.Background()); got != wantDelay {
			t.Fatalf("failure %d: delay = %s, want %s", i+1, got, wantDelay)
		}
	}
	if len(*logs) != 2 || !strings.Contains((*logs)[0], "could not ask") || !strings.Contains((*logs)[1], "posting to the status sidecar failed") {
		t.Fatalf("logs = %q, want one fallback line and one post-failure line", *logs)
	}
	// With the env off, an unreachable sidecar means no read at all.
	reader.reads = 0
	c.EnvEnabled = false
	c.Cycle(context.Background())
	if reader.reads != 0 {
		t.Fatalf("env off and no answer: reads = %d, want 0", reader.reads)
	}
}

func TestRunStopsWithTheContext(t *testing.T) {
	reader := &fakeReader{report: testReport()}
	c, sidecar, _ := newTestCollector(t, reader)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx, 0); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sidecar.mu.Lock()
		posted := len(sidecar.bodies)
		sidecar.mu.Unlock()
		if posted > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run never completed a first cycle")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the context ended")
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{}
	getenv := func(name string) string { return env[name] }
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	if got, want := ConfigFromEnv(getenv, logf), (Config{Interval: 5 * time.Minute, InitialDelay: 45 * time.Second, SidecarURL: "http://127.0.0.1:8091", EnvEnabled: true}); got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	env = map[string]string{
		"KYBER_SUBSCRIPTION_LIMITS_INTERVAL":      "10s",
		"KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY": "-3s",
		"KYBER_SIDECAR_URL":                       "http://sidecar:1/",
		"KYBER_SUBSCRIPTION_USAGE":                "off",
	}
	if got, want := ConfigFromEnv(getenv, logf), (Config{Interval: time.Minute, InitialDelay: 0, SidecarURL: "http://sidecar:1", EnvEnabled: false}); got != want {
		t.Fatalf("clamped = %+v, want %+v", got, want)
	}
	if len(logs) != 0 {
		t.Fatalf("unexpected logs: %q", logs)
	}
	env = map[string]string{"KYBER_SUBSCRIPTION_LIMITS_INTERVAL": "soon"}
	if got := ConfigFromEnv(getenv, logf); got.Interval != DefaultInterval {
		t.Fatalf("invalid interval = %s, want the default", got.Interval)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "KYBER_SUBSCRIPTION_LIMITS_INTERVAL") {
		t.Fatalf("logs = %q, want one line naming the variable", logs)
	}
}

func TestEnabledFromEnv(t *testing.T) {
	for value, want := range map[string]bool{"": true, "on": true, "off": false, "OFF": false, " off\n": false, "false": true, "0": true} {
		if got := EnabledFromEnv(value); got != want {
			t.Errorf("EnabledFromEnv(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestDisplayPlan(t *testing.T) {
	for in, want := range map[string]string{"max_20x": "Max 20x", "pro": "Pro", "prolite": "Prolite", "plus": "Plus", "": "", "team-premium": "Team premium"} {
		if got := DisplayPlan(in); got != want {
			t.Errorf("DisplayPlan(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTruncateKeepsWholeCharacters(t *testing.T) {
	long := strings.Repeat("é", 10)
	if got := Truncate(long, 7); got != "ééé" {
		t.Fatalf("Truncate = %q, want three whole characters", got)
	}
	if got := Truncate("short", 7); got != "short" {
		t.Fatalf("Truncate = %q", got)
	}
}
