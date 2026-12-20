// Package collector is the runtime-neutral half of an in-pod
// subscription-limits collector (MAT-237). A runtime supplies a Read function
// that asks its own CLI for the account and the limits; this package does
// everything else, identically for every runtime:
//
//   - before each cycle, asks the status sidecar whether the operator allows
//     collection for this agent (GET /subscription-limits), falling back to
//     the boot-time KYBER_SUBSCRIPTION_USAGE value when there is no usable
//     answer;
//   - posts the report to the sidecar (POST /subscription-limits);
//   - backs off while the sidecar keeps answering 502;
//   - logs a state when it is entered, not on every cycle it persists.
//
// It imports no storage or cluster client, so runtime images can link it.
package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

const (
	// DefaultInterval is the time between cycles; MinInterval is the floor
	// for a configured one.
	DefaultInterval = 5 * time.Minute
	MinInterval     = time.Minute
	// DefaultInitialDelay is the wait before the first cycle.
	DefaultInitialDelay = 45 * time.Second
	// DefaultSidecarURL is the in-pod status sidecar.
	DefaultSidecarURL = "http://127.0.0.1:8091"

	// After this many consecutive 502s from the sidecar (the control plane
	// refused the report, for example because the agent is opted out, or is
	// unreachable) the collector doubles its wait each cycle up to maxBackoff.
	refusalThreshold = 3
	maxBackoff       = time.Hour

	// consentTimeout bounds the per-cycle "is collection enabled" question.
	consentTimeout = 5 * time.Second

	// A sidecar that is still binding at boot is retried sooner than a full
	// interval, a few times.
	quickRetryDelay = time.Minute
	quickRetries    = 3

	limitsPath = "/subscription-limits"
)

// ReadFunc asks the runtime for the account and its limits. It returns a nil
// report plus a state and a message when there is nothing to post; the
// message is logged once when the state is entered. Messages must never
// contain the account email or the provider's raw output.
type ReadFunc func(ctx context.Context) (report *subscriptionlimits.Report, state, msg string)

// Collector runs one ask-read-post cycle at a time. It is not safe for
// concurrent use.
type Collector struct {
	Read       ReadFunc
	SidecarURL string
	Client     *http.Client
	Interval   time.Duration
	Logf       func(format string, args ...any)

	// EnvEnabled is the boot-time KYBER_SUBSCRIPTION_USAGE value. It is only
	// the fallback for a cycle whose consent check got no usable answer.
	EnvEnabled bool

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

// Config is the environment every collector reads the same way.
type Config struct {
	Interval     time.Duration
	InitialDelay time.Duration
	SidecarURL   string
	EnvEnabled   bool
}

// ConfigFromEnv reads KYBER_SUBSCRIPTION_LIMITS_INTERVAL (default 5m, minimum
// 1m), KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY (default 45s),
// KYBER_SIDECAR_URL and KYBER_SUBSCRIPTION_USAGE. An unparsable duration is
// reported through logf and replaced by its default.
func ConfigFromEnv(getenv func(string) string, logf func(format string, args ...any)) Config {
	cfg := Config{
		Interval:     durationEnv(getenv, logf, "KYBER_SUBSCRIPTION_LIMITS_INTERVAL", DefaultInterval),
		InitialDelay: durationEnv(getenv, logf, "KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY", DefaultInitialDelay),
		SidecarURL:   strings.TrimRight(getenv("KYBER_SIDECAR_URL"), "/"),
		EnvEnabled:   EnabledFromEnv(getenv("KYBER_SUBSCRIPTION_USAGE")),
	}
	if cfg.Interval < MinInterval {
		cfg.Interval = MinInterval
	}
	if cfg.InitialDelay < 0 {
		cfg.InitialDelay = 0
	}
	if cfg.SidecarURL == "" {
		cfg.SidecarURL = DefaultSidecarURL
	}
	return cfg
}

// New builds a Collector from the shared configuration.
func New(cfg Config, read ReadFunc, logf func(format string, args ...any)) *Collector {
	return &Collector{
		Read:       read,
		SidecarURL: cfg.SidecarURL,
		Client:     &http.Client{Timeout: 10 * time.Second},
		Interval:   cfg.Interval,
		EnvEnabled: cfg.EnvEnabled,
		Logf:       logf,
	}
}

// EnabledFromEnv reads the boot-time fallback: the controller passes
// KYBER_SUBSCRIPTION_USAGE=on|off; only an explicit "off" means off, so an
// older control plane that sets nothing leaves collection on.
func EnabledFromEnv(value string) bool {
	return !strings.EqualFold(strings.TrimSpace(value), "off")
}

func durationEnv(getenv func(string) string, logf func(format string, args ...any), name string, fallback time.Duration) time.Duration {
	raw := getenv(name)
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		logf("ignoring invalid %s; using %s", name, fallback)
		return fallback
	}
	return d
}

// Run waits initialDelay, then cycles until ctx ends. A failed cycle never
// stops it.
func (c *Collector) Run(ctx context.Context, initialDelay time.Duration) {
	if !sleep(ctx, initialDelay) {
		return
	}
	for {
		if !sleep(ctx, c.Cycle(ctx)) {
			return
		}
	}
}

// sleep waits for d or until ctx ends; it reports whether to keep going.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// note logs msg only when the collector's state changes.
func (c *Collector) note(state, msg string) {
	if c.lastState == state {
		return
	}
	c.lastState = state
	c.Logf("%s", msg)
}

// Cycle does one poll and returns how long to wait before the next one.
func (c *Collector) Cycle(ctx context.Context) time.Duration {
	if !c.allowed(ctx) {
		// Opted out: run nothing at all, and start from a clean slate when
		// collection comes back.
		c.postFailures, c.refusals = 0, 0
		c.lastState = ""
		return c.Interval
	}
	report, state, msg := c.Read(ctx)
	if report == nil {
		c.note(state, msg)
		return c.Interval
	}
	status, err := c.post(ctx, report)
	if err == nil {
		c.postFailures, c.refusals = 0, 0
		c.note("reporting", fmt.Sprintf("reporting subscription limits (%d limits)", len(report.Limits)))
		return c.Interval
	}
	c.postFailures++
	if status == http.StatusBadGateway {
		c.refusals++
		c.note("refused", "the status sidecar answered 502 (the control plane refused the report or is unreachable); backing off while it lasts")
		return c.refusalDelay()
	}
	c.refusals = 0
	c.note("post-failed", fmt.Sprintf("posting to the status sidecar failed: %v", err))
	if c.postFailures <= quickRetries && quickRetryDelay < c.Interval {
		return quickRetryDelay
	}
	return c.Interval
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
func (c *Collector) allowed(ctx context.Context) bool {
	enabled, err := c.askEnabled(ctx)
	var outcome, msg string
	switch {
	case err == nil && enabled:
		outcome = consentEnabled
		if c.lastConsent == consentDisabled || c.lastConsent == consentFallbackOff {
			msg = "subscription usage collection is on for this agent; polling"
		}
	case err == nil:
		outcome = consentDisabled
		msg = "subscription usage collection is off for this agent; not polling until it is turned on"
	case c.EnvEnabled:
		outcome = consentFallbackOn
		msg = fmt.Sprintf("could not ask whether collection is enabled (%v); polling, as KYBER_SUBSCRIPTION_USAGE is not off", err)
	default:
		outcome = consentFallbackOff
		msg = fmt.Sprintf("could not ask whether collection is enabled (%v); not polling, as KYBER_SUBSCRIPTION_USAGE is off", err)
	}
	if outcome != c.lastConsent {
		c.lastConsent = outcome
		if msg != "" {
			c.Logf("%s", msg)
		}
	}
	return outcome == consentEnabled || outcome == consentFallbackOn
}

// askEnabled GETs the sidecar's /subscription-limits. Only a 200 whose body
// has a boolean "enabled" is an answer; everything else is an error. Error
// text names a status or a failure class only, so a persisting failure maps
// to one log line.
func (c *Collector) askEnabled(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, consentTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.SidecarURL+limitsPath, nil)
	if err != nil {
		return false, errors.New("invalid sidecar URL")
	}
	resp, err := c.Client.Do(req)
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
func (c *Collector) refusalDelay() time.Duration {
	limit := maxBackoff
	if limit < c.Interval {
		limit = c.Interval
	}
	delay := c.Interval
	for i := refusalThreshold; i <= c.refusals && delay < limit; i++ {
		delay *= 2
	}
	if delay > limit {
		delay = limit
	}
	return delay
}

// post sends the report to the sidecar. It returns the HTTP status (0 when
// the request never got an answer) and a non-nil error for anything but 2xx.
func (c *Collector) post(ctx context.Context, report *subscriptionlimits.Report) (int, error) {
	body, err := json.Marshal(report)
	if err != nil {
		return 0, fmt.Errorf("encoding report: %w", err)
	}
	if len(body) > subscriptionlimits.MaxReportBytes {
		return 0, fmt.Errorf("report is %d bytes, over the %d byte cap", len(body), subscriptionlimits.MaxReportBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.SidecarURL+limitsPath, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Client.Do(req)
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

// DisplayPlan turns a provider's plan identifier into the label the PWA shows
// verbatim: "max_20x" -> "Max 20x", "pro" -> "Pro". Separators become spaces
// and the first letter is capitalised; anything else is left as reported.
func DisplayPlan(plan string) string {
	plan = strings.Join(strings.FieldsFunc(plan, func(r rune) bool { return r == '_' || r == '-' || r == ' ' }), " ")
	if plan == "" {
		return ""
	}
	return strings.ToUpper(plan[:1]) + plan[1:]
}

// Truncate cuts s to at most max bytes without splitting a UTF-8 sequence.
func Truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}
