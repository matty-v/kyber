// Package subscriptionlimits defines the runtime-neutral wire contract for a
// subscription-limits reading (MAT-237): how full an agent's flat-rate
// provider subscription is, and when each limit resets.
//
// A Report is what an in-pod poller sends to the status sidecar's
// /subscription-limits path. A Reading is what the control plane stores after
// validating the report and stamping the trusted fields. The package has no
// storage or HTTP dependencies so runtime images can import it.
//
// Not carried here, by design: dollar costs, tokens, credentials and
// usage-credit balances.
package subscriptionlimits

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
)

// MaxReportBytes caps a report body, at the sidecar and again at the control
// plane.
const MaxReportBytes = 8 << 10

// Bounds on a report. A provider reports a handful of limits; these only stop
// a broken or hostile pod from storing an unbounded record.
const (
	MaxLimits        = 32
	MaxEmailLength   = 254
	MaxPlanLength    = 64
	MaxScopeLength   = 128
	MaxWindowMinutes = 366 * 24 * 60
)

// Provider is the subscription's provider.
type Provider string

const (
	ProviderAnthropic Provider = "anthropic"
	ProviderOpenAI    Provider = "openai"
)

// Kind classifies a limit's window. Providers add limits over time, so
// anything that is not a session or weekly window is reported as KindOther
// with a Scope naming it.
type Kind string

const (
	KindSession Kind = "session"
	KindWeekly  Kind = "weekly"
	KindOther   Kind = "other"
)

// ErrInvalid marks a report the control plane refuses to store.
var ErrInvalid = errors.New("invalid subscription limits report")

// Account is the sign-in the agent's subscription belongs to. Readings are
// grouped into subscriptions by provider plus Email.
type Account struct {
	Email string `json:"email"`
	Plan  string `json:"plan,omitempty"`
}

// Limit is one rolling limit on the subscription. A limit the provider did
// not report is left out of the list; it is never sent as zero.
type Limit struct {
	Kind Kind `json:"kind"`
	// Scope names what the limit covers when it is narrower than the whole
	// subscription: a model name such as "Fable", or the provider's limit id.
	Scope string `json:"scope,omitempty"`
	// PercentUsed is 0 to 100.
	PercentUsed float64 `json:"percentUsed"`
	// ResetsAt is when the window resets. Nil when the provider did not say.
	ResetsAt *time.Time `json:"resetsAt,omitempty"`
	// WindowMinutes is the window length when known, otherwise 0.
	WindowMinutes int `json:"windowMinutes,omitempty"`
}

// Report is the body an in-pod poller posts. It names no agent: the control
// plane takes the agent from the pod token.
type Report struct {
	Provider Provider `json:"provider"`
	Account  Account  `json:"account"`
	Limits   []Limit  `json:"limits"`
}

// Reading is a validated Report plus the fields only the control plane sets.
type Reading struct {
	Provider Provider `json:"provider"`
	Account  Account  `json:"account"`
	Limits   []Limit  `json:"limits"`
	// AgentUID is the UID of the Agent the reading was accepted for, so a
	// reading never carries over to a later agent that reuses the name.
	AgentUID string `json:"agentUID,omitempty"`
	// ObservedAt is when the control plane accepted the report.
	ObservedAt time.Time `json:"observedAt"`
}

// Clone returns a deep copy, so a store can hand out readings without sharing
// its own slices and pointers.
func (r *Reading) Clone() *Reading {
	if r == nil {
		return nil
	}
	out := *r
	out.Limits = make([]Limit, len(r.Limits))
	for i, limit := range r.Limits {
		if limit.ResetsAt != nil {
			resetsAt := *limit.ResetsAt
			limit.ResetsAt = &resetsAt
		}
		out.Limits[i] = limit
	}
	return &out
}

// Stale reports whether the limit's window has already reset, which makes its
// percentage out of date until the next reading.
func (l Limit) Stale(now time.Time) bool {
	return l.ResetsAt != nil && !l.ResetsAt.After(now)
}

// wireReport decodes with pointers so a missing field is distinguishable from
// a zero value.
type wireReport struct {
	Provider *string `json:"provider"`
	Account  *struct {
		Email *string `json:"email"`
		Plan  *string `json:"plan"`
	} `json:"account"`
	Limits *[]wireLimit `json:"limits"`
}

type wireLimit struct {
	Kind          *string    `json:"kind"`
	Scope         *string    `json:"scope"`
	PercentUsed   *float64   `json:"percentUsed"`
	ResetsAt      *time.Time `json:"resetsAt"`
	WindowMinutes *int       `json:"windowMinutes"`
}

// ParseReport validates and normalises a posted report. Percentages are
// clamped to 0..100; the account email is trimmed and lower-cased; reset
// times are converted to UTC. Fields this version does not know are ignored,
// so a newer runtime image can talk to an older control plane. Every refusal
// wraps ErrInvalid.
func ParseReport(data []byte) (Report, error) {
	if len(data) > MaxReportBytes {
		return Report{}, fmt.Errorf("%w: body larger than %d bytes", ErrInvalid, MaxReportBytes)
	}
	var wire wireReport
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&wire); err != nil {
		return Report{}, fmt.Errorf("%w: decoding body: %v", ErrInvalid, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Report{}, fmt.Errorf("%w: trailing data after the report", ErrInvalid)
	}
	if wire.Provider == nil {
		return Report{}, fmt.Errorf("%w: provider is required", ErrInvalid)
	}
	report := Report{Provider: Provider(*wire.Provider)}
	if report.Provider != ProviderAnthropic && report.Provider != ProviderOpenAI {
		return Report{}, fmt.Errorf("%w: provider must be anthropic or openai", ErrInvalid)
	}
	if wire.Account == nil || wire.Account.Email == nil {
		return Report{}, fmt.Errorf("%w: account.email is required", ErrInvalid)
	}
	report.Account.Email = strings.ToLower(strings.TrimSpace(*wire.Account.Email))
	if report.Account.Email == "" || len(report.Account.Email) > MaxEmailLength || !printable(report.Account.Email, false) {
		return Report{}, fmt.Errorf("%w: account.email is empty, too long or not printable", ErrInvalid)
	}
	if wire.Account.Plan != nil {
		report.Account.Plan = strings.TrimSpace(*wire.Account.Plan)
		if len(report.Account.Plan) > MaxPlanLength || !printable(report.Account.Plan, true) {
			return Report{}, fmt.Errorf("%w: account.plan is too long or not printable", ErrInvalid)
		}
	}
	if wire.Limits == nil {
		return Report{}, fmt.Errorf("%w: limits is required", ErrInvalid)
	}
	if len(*wire.Limits) > MaxLimits {
		return Report{}, fmt.Errorf("%w: more than %d limits", ErrInvalid, MaxLimits)
	}
	report.Limits = make([]Limit, 0, len(*wire.Limits))
	for i, in := range *wire.Limits {
		limit, err := in.normalize()
		if err != nil {
			return Report{}, fmt.Errorf("%w: limits[%d]: %v", ErrInvalid, i, err)
		}
		report.Limits = append(report.Limits, limit)
	}
	return report, nil
}

func (w wireLimit) normalize() (Limit, error) {
	if w.Kind == nil {
		return Limit{}, errors.New("kind is required")
	}
	limit := Limit{Kind: Kind(*w.Kind)}
	if limit.Kind != KindSession && limit.Kind != KindWeekly && limit.Kind != KindOther {
		return Limit{}, errors.New("kind must be session, weekly or other")
	}
	if w.Scope != nil {
		limit.Scope = strings.TrimSpace(*w.Scope)
		if len(limit.Scope) > MaxScopeLength || !printable(limit.Scope, true) {
			return Limit{}, errors.New("scope is too long or not printable")
		}
	}
	if w.PercentUsed == nil {
		return Limit{}, errors.New("percentUsed is required")
	}
	if math.IsNaN(*w.PercentUsed) || math.IsInf(*w.PercentUsed, 0) {
		return Limit{}, errors.New("percentUsed is not a number")
	}
	limit.PercentUsed = math.Min(100, math.Max(0, *w.PercentUsed))
	if w.ResetsAt != nil {
		if w.ResetsAt.IsZero() {
			return Limit{}, errors.New("resetsAt is not a real time")
		}
		resetsAt := w.ResetsAt.UTC()
		limit.ResetsAt = &resetsAt
	}
	if w.WindowMinutes != nil {
		if *w.WindowMinutes < 0 || *w.WindowMinutes > MaxWindowMinutes {
			return Limit{}, errors.New("windowMinutes is out of range")
		}
		limit.WindowMinutes = *w.WindowMinutes
	}
	return limit, nil
}

// printable rejects control characters and invalid UTF-8; spaces are allowed
// only where a display name may contain them.
func printable(s string, allowSpace bool) bool {
	for _, r := range s {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) || (!allowSpace && unicode.IsSpace(r)) {
			return false
		}
	}
	return true
}
