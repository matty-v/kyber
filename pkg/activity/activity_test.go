package activity

import (
	"testing"
	"time"
)

func TestProject(t *testing.T) {
	now := time.Date(2026, 11, 22, 20, 0, 0, 0, time.UTC)
	base := Input{Running: true, ContactAt: now, Inventory: &Inventory{ObservedAt: now, LastWorkedAt: now, Complete: true}}
	cases := []struct {
		name   string
		change func(*Input)
		want   State
		reason string
	}{
		{"stopped", func(i *Input) { i.Running = false }, Excluded, "lifecycle"},
		{"stop requested before phase", func(i *Input) { i.StopPending = true }, Excluded, "lifecycle"},
		{"missing contact", func(i *Input) { i.ContactAt = time.Time{} }, Unavailable, "contact_missing"},
		{"contact boundary", func(i *Input) { i.ContactAt = now.Add(-ContactLease) }, Unavailable, "contact_stale"},
		{"future contact", func(i *Input) { i.ContactAt = now.Add(time.Second) }, Unavailable, "contact_stale"},
		{"legacy", func(i *Input) { i.Inventory = nil }, Unavailable, "legacy_reporting"},
		{"partial", func(i *Input) { i.Inventory.Complete = false }, Unavailable, "inventory_incomplete"},
		{"work lease boundary", func(i *Input) {
			i.Inventory.ObservedAt = now.Add(-WorkLease)
			i.Inventory.LastWorkedAt = i.Inventory.ObservedAt
		}, Unavailable, "reporter_stale"},
		{"future observation", func(i *Input) { i.Inventory.ObservedAt = now.Add(time.Second) }, Unavailable, "reporter_stale"},
		{"negative count", func(i *Input) { i.Inventory.Background = -1 }, Unavailable, "inventory_invalid"},
		{"unbounded count", func(i *Input) { i.Inventory.Background = MaxJobs + 1 }, Unavailable, "inventory_invalid"},
		{"future work", func(i *Input) { i.Inventory.LastWorkedAt = now.Add(time.Second) }, Unavailable, "inventory_invalid"},
		{"foreground wins", func(i *Input) { i.Inventory.Foreground = 1; i.Inventory.Background = 3 }, Working, ""},
		{"background", func(i *Input) { i.Inventory.Background = 2 }, Background, ""},
		{"waiting", func(i *Input) {}, Waiting, ""},
		{"never worked", func(i *Input) { i.Inventory.LastWorkedAt = time.Time{} }, Excluded, "outside_history"},
		{"history boundary", func(i *Input) { i.Inventory.LastWorkedAt = now.Add(-RecentWindow) }, Excluded, "outside_history"},
		{"old pending reply", func(i *Input) { i.Inventory.LastWorkedAt = now.Add(-2 * RecentWindow); i.Inventory.NeedsInput = true }, Waiting, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := base
			copy := *base.Inventory
			i.Inventory = &copy
			c.change(&i)
			v := Project(i, now)
			if v.State != c.want || v.Reason != c.reason {
				t.Fatalf("got %+v, want %s/%s", v, c.want, c.reason)
			}
		})
	}
}
func TestExpiryUsesEarlierContactBoundary(t *testing.T) {
	now := time.Now().UTC()
	v := Project(Input{Running: true, ContactAt: now.Add(-80 * time.Second), Inventory: &Inventory{ObservedAt: now, LastWorkedAt: now, Complete: true, Foreground: 1}}, now)
	if !v.ExpiresAt.Equal(now.Add(10 * time.Second)) {
		t.Fatal(v)
	}
}

func TestProjectSubagentCounts(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	n := func(v int) *int { return &v }
	cases := []struct {
		name           string
		inv            Inventory
		contact        time.Time
		wantState      State
		wantTotal      *int
		wantBackground *int
	}{
		{"working with both kinds", Inventory{Foreground: 3, Background: 4, ForegroundSubagents: n(2), BackgroundSubagents: n(1)}, now, Working, n(3), n(1)},
		{"background only", Inventory{Background: 2, ForegroundSubagents: n(0), BackgroundSubagents: n(2)}, now, Background, n(2), n(2)},
		{"waiting reports zero", Inventory{ForegroundSubagents: n(0), BackgroundSubagents: n(0)}, now, Waiting, n(0), n(0)},
		{"needs input keeps background subagents", Inventory{Background: 1, NeedsInput: true, ForegroundSubagents: n(0), BackgroundSubagents: n(1)}, now, Background, n(1), n(1)},
		{"old reporter omits counts", Inventory{Foreground: 2, Background: 1}, now, Working, nil, nil},
		{"only one count is unknown", Inventory{Foreground: 2, ForegroundSubagents: n(1)}, now, Working, nil, nil},
		{"foreground subset exceeded", Inventory{Foreground: 1, Background: 5, ForegroundSubagents: n(2), BackgroundSubagents: n(0)}, now, Working, nil, nil},
		{"background subset exceeded", Inventory{Foreground: 1, Background: 1, ForegroundSubagents: n(0), BackgroundSubagents: n(2)}, now, Working, nil, nil},
		{"negative count", Inventory{Foreground: 1, ForegroundSubagents: n(-1), BackgroundSubagents: n(0)}, now, Working, nil, nil},
		{"incomplete drops counts", Inventory{Foreground: 2, ForegroundSubagents: n(1), BackgroundSubagents: n(0)}, now, Unavailable, nil, nil},
		{"expired drops counts", Inventory{Foreground: 2, ForegroundSubagents: n(1), BackgroundSubagents: n(0)}, now, Unavailable, nil, nil},
		{"no contact drops counts", Inventory{Foreground: 2, ForegroundSubagents: n(1), BackgroundSubagents: n(0)}, time.Time{}, Unavailable, nil, nil},
		{"outside history drops counts", Inventory{ForegroundSubagents: n(0), BackgroundSubagents: n(0)}, now, Excluded, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			inv := c.inv
			inv.ObservedAt, inv.LastWorkedAt, inv.Complete = now, now, c.name != "incomplete drops counts"
			if c.name == "expired drops counts" {
				inv.ObservedAt, inv.LastWorkedAt = now.Add(-WorkLease), now.Add(-WorkLease)
			}
			if c.name == "outside history drops counts" {
				inv.LastWorkedAt = time.Time{}
			}
			v := Project(Input{Running: true, ContactAt: c.contact, Inventory: &inv}, now)
			if v.State != c.wantState {
				t.Fatalf("state=%s want %s (%+v)", v.State, c.wantState, v)
			}
			if v.Foreground != inv.Foreground && v.State != Unavailable && v.State != Excluded {
				t.Fatalf("subagent counts changed the total: %+v", v)
			}
			if !equalCount(v.SubagentCount, c.wantTotal) || !equalCount(v.BackgroundSubagentCount, c.wantBackground) {
				t.Fatalf("subagents=%v background=%v want %v/%v", deref(v.SubagentCount), deref(v.BackgroundSubagentCount), deref(c.wantTotal), deref(c.wantBackground))
			}
		})
	}
}

func TestSnapshotSubagentValidation(t *testing.T) {
	now := time.Now().UTC()
	n := func(v int32) *int32 { return &v }
	cases := []struct {
		name   string
		fg, bg int32
		fgSub  *int32
		bgSub  *int32
		want   bool
	}{
		{"absent is valid", 1, 1, nil, nil, true},
		{"subsets", 2, 3, n(1), n(3), true},
		{"equal to totals", 1, 1, n(1), n(1), true},
		{"one missing", 1, 1, n(1), nil, false},
		{"other missing", 1, 1, nil, n(0), false},
		{"foreground exceeds total", 1, 5, n(2), n(0), false},
		{"background exceeds total", 5, 1, n(0), n(2), false},
		{"negative", 1, 1, n(-1), n(0), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Snapshot{ObservedAt: now, LastWorkedAt: now, Complete: true, Foreground: c.fg, Background: c.bg, ForegroundSubagents: c.fgSub, BackgroundSubagents: c.bgSub}
			if got := s.Valid(now); got != c.want {
				t.Fatalf("Valid=%v want %v", got, c.want)
			}
			stripped := s.WithoutSubagents()
			if !stripped.Valid(now) || stripped.ForegroundSubagents != nil || stripped.BackgroundSubagents != nil || stripped.Foreground != c.fg || stripped.Background != c.bg {
				t.Fatalf("stripped snapshot %+v", stripped)
			}
		})
	}
}

func equalCount(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
