package activity

import "time"

// ObserverIdentity is purpose separated from the runtime's ordinary pod token.
func ObserverIdentity(name, agentUID string) string {
	return "activity-observer:" + name + ":" + agentUID
}

// Registration contains metadata supplied by the platform sidecar, never by a
// runtime event. The API issues an epoch only after checking current ownership
// and the native sidecar container lifetime through a direct Kubernetes read.
type Registration struct {
	PodUID   string    `json:"podUID"`
	BootID   string    `json:"bootID"`
	BootedAt time.Time `json:"bootedAt"`
}
type RegistrationResponse struct {
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
}

// Snapshot contains counts only: no commands, handles, output, or credentials.
//
// ForegroundSubagents and BackgroundSubagents are optional SUBSETS of
// Foreground and Background: the native subagents inside those totals. They
// never add work. A reporter that does not observe subagents omits both;
// absent means unknown, never zero.
type Snapshot struct {
	ObservedAt          time.Time `json:"observedAt"`
	LastWorkedAt        time.Time `json:"lastWorkedAt"`
	Foreground          int32     `json:"foreground"`
	Background          int32     `json:"background"`
	Complete            bool      `json:"complete"`
	NeedsInput          bool      `json:"needsInput"`
	ForegroundSubagents *int32    `json:"foregroundSubagents,omitempty"`
	BackgroundSubagents *int32    `json:"backgroundSubagents,omitempty"`
}
type Report struct {
	Registration
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
	Snapshot
}

func (s Snapshot) Valid(now time.Time) bool {
	return !s.ObservedAt.IsZero() && !s.ObservedAt.After(now) && now.Sub(s.ObservedAt) < 2*ObservationInterval &&
		!s.LastWorkedAt.After(s.ObservedAt) && s.Foreground >= 0 && s.Foreground <= MaxJobs && s.Background >= 0 && s.Background <= MaxJobs &&
		SubagentsValid(s.ForegroundSubagents, s.BackgroundSubagents, s.Foreground, s.Background)
}

// SubagentsValid reports whether optional subagent counts are consistent with
// their totals: both absent, or both present, non-negative and each no greater
// than its total (and therefore no greater than MaxJobs).
func SubagentsValid[T int | int32](foregroundSubagents, backgroundSubagents *T, foreground, background T) bool {
	if foregroundSubagents == nil || backgroundSubagents == nil {
		return foregroundSubagents == nil && backgroundSubagents == nil
	}
	return *foregroundSubagents >= 0 && *foregroundSubagents <= foreground && *backgroundSubagents >= 0 && *backgroundSubagents <= background
}

// WithoutSubagents returns the snapshot with its optional subagent counts
// removed: the form an older receiver that predates them accepts.
func (s Snapshot) WithoutSubagents() Snapshot {
	s.ForegroundSubagents, s.BackgroundSubagents = nil, nil
	return s
}
