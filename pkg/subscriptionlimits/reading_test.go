package subscriptionlimits_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

func TestParseReport(t *testing.T) {
	reset := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		body string
		want subscriptionlimits.Report
	}{
		{
			name: "session weekly and scoped limits keep their order",
			body: `{"provider":"anthropic","account":{"email":"matt@example.com","plan":"max"},"limits":[
				{"kind":"session","percentUsed":12.5,"resetsAt":"2026-12-24T09:00:00Z","windowMinutes":300},
				{"kind":"weekly","percentUsed":29,"resetsAt":"2026-12-24T09:00:00Z","windowMinutes":10080},
				{"kind":"weekly","scope":"Fable","percentUsed":54,"resetsAt":"2026-12-24T09:00:00Z"}]}`,
			want: subscriptionlimits.Report{
				Provider: subscriptionlimits.ProviderAnthropic,
				Account:  subscriptionlimits.Account{Email: "matt@example.com", Plan: "max"},
				Limits: []subscriptionlimits.Limit{
					{Kind: subscriptionlimits.KindSession, PercentUsed: 12.5, ResetsAt: &reset, WindowMinutes: 300},
					{Kind: subscriptionlimits.KindWeekly, PercentUsed: 29, ResetsAt: &reset, WindowMinutes: 10080},
					{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: 54, ResetsAt: &reset},
				},
			},
		},
		{
			name: "percent above 100 is clamped",
			body: `{"provider":"openai","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":140}]}`,
			want: subscriptionlimits.Report{Provider: subscriptionlimits.ProviderOpenAI, Account: subscriptionlimits.Account{Email: "a@example.com"},
				Limits: []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 100}}},
		},
		{
			name: "negative percent is clamped",
			body: `{"provider":"openai","account":{"email":"a@example.com"},"limits":[{"kind":"other","scope":"codex_other","percentUsed":-3}]}`,
			want: subscriptionlimits.Report{Provider: subscriptionlimits.ProviderOpenAI, Account: subscriptionlimits.Account{Email: "a@example.com"},
				Limits: []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindOther, Scope: "codex_other", PercentUsed: 0}}},
		},
		{
			name: "email is trimmed and lower-cased so one account groups together",
			body: `{"provider":"anthropic","account":{"email":"  Matt@Example.COM "},"limits":[]}`,
			want: subscriptionlimits.Report{Provider: subscriptionlimits.ProviderAnthropic, Account: subscriptionlimits.Account{Email: "matt@example.com"},
				Limits: []subscriptionlimits.Limit{}},
		},
		{
			name: "reset time is converted to UTC",
			body: `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":1,"resetsAt":"2026-12-24T02:00:00-07:00"}]}`,
			want: subscriptionlimits.Report{Provider: subscriptionlimits.ProviderAnthropic, Account: subscriptionlimits.Account{Email: "a@example.com"},
				Limits: []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 1, ResetsAt: &reset}}},
		},
		{
			name: "unknown and pod-supplied trusted fields are ignored",
			body: `{"provider":"anthropic","agent":"someone-else","agentUID":"x","observedAt":"1999-01-01T00:00:00Z","account":{"email":"a@example.com","orgName":"x"},"limits":[{"kind":"session","percentUsed":5,"severity":"warning"}]}`,
			want: subscriptionlimits.Report{Provider: subscriptionlimits.ProviderAnthropic, Account: subscriptionlimits.Account{Email: "a@example.com"},
				Limits: []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindSession, PercentUsed: 5}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := subscriptionlimits.ParseReport([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseReport: %v", err)
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(tc.want)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("got  %s\nwant %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestParseReportRejectsMalformed(t *testing.T) {
	manyLimits := `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[` +
		strings.TrimSuffix(strings.Repeat(`{"kind":"other","percentUsed":1},`, subscriptionlimits.MaxLimits+1), ",") + `]}`
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ``},
		{"not json", `provider=anthropic`},
		{"json array", `[]`},
		{"trailing data", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[]} {}`},
		{"missing provider", `{"account":{"email":"a@example.com"},"limits":[]}`},
		{"unknown provider", `{"provider":"google","account":{"email":"a@example.com"},"limits":[]}`},
		{"missing account", `{"provider":"anthropic","limits":[]}`},
		{"missing email", `{"provider":"anthropic","account":{"plan":"max"},"limits":[]}`},
		{"blank email", `{"provider":"anthropic","account":{"email":"   "},"limits":[]}`},
		{"email with a control character", `{"provider":"anthropic","account":{"email":"a\u0000@example.com"},"limits":[]}`},
		{"email with a space", `{"provider":"anthropic","account":{"email":"a b@example.com"},"limits":[]}`},
		{"email too long", `{"provider":"anthropic","account":{"email":"` + strings.Repeat("a", subscriptionlimits.MaxEmailLength+1) + `"},"limits":[]}`},
		{"plan too long", `{"provider":"anthropic","account":{"email":"a@example.com","plan":"` + strings.Repeat("p", subscriptionlimits.MaxPlanLength+1) + `"},"limits":[]}`},
		{"missing limits", `{"provider":"anthropic","account":{"email":"a@example.com"}}`},
		{"limits not a list", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":{}}`},
		{"too many limits", manyLimits},
		{"missing kind", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"percentUsed":1}]}`},
		{"provider-native kind", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly_all","percentUsed":1}]}`},
		{"missing percent", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly"}]}`},
		{"percent as string", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":"54"}]}`},
		{"percent overflow", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":1e999}]}`},
		{"reset time not RFC 3339", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":1,"resetsAt":1798102800}]}`},
		{"negative window", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":1,"windowMinutes":-1}]}`},
		{"window too long", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":1,"windowMinutes":99999999}]}`},
		{"scope too long", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[{"kind":"weekly","percentUsed":1,"scope":"` + strings.Repeat("s", subscriptionlimits.MaxScopeLength+1) + `"}]}`},
		{"oversized body", `{"provider":"anthropic","account":{"email":"a@example.com"},"limits":[],"pad":"` + strings.Repeat("x", subscriptionlimits.MaxReportBytes) + `"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := subscriptionlimits.ParseReport([]byte(tc.body))
			if !errors.Is(err, subscriptionlimits.ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestLimitStale(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Minute)
	tests := []struct {
		name     string
		resetsAt *time.Time
		want     bool
	}{
		{"reset time has passed", &past, true},
		{"reset time is now", &now, true},
		{"reset time is ahead", &future, false},
		{"reset time unknown", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := (subscriptionlimits.Limit{ResetsAt: tc.resetsAt}).Stale(now); got != tc.want {
				t.Errorf("Stale = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadingCloneIsDeep(t *testing.T) {
	reset := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	original := &subscriptionlimits.Reading{Limits: []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, PercentUsed: 10, ResetsAt: &reset}}}
	clone := original.Clone()
	clone.Limits[0].PercentUsed = 99
	*clone.Limits[0].ResetsAt = reset.Add(time.Hour)
	if original.Limits[0].PercentUsed != 10 || !original.Limits[0].ResetsAt.Equal(reset) {
		t.Errorf("mutating the clone changed the original: %+v", original.Limits[0])
	}
	if (*subscriptionlimits.Reading)(nil).Clone() != nil {
		t.Error("Clone of nil is not nil")
	}
}
