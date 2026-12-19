package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/matty-v/kyber/pkg/activity"
)

func TestWorkInventoryIdentityAndNoReplayRenewal(t *testing.T) {
	var reports []activity.Report
	registrations := 0
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-private-observer" {
			t.Error("observer credential not used")
		}
		if r.URL.Path == "/internal/activity-observers/fixture/register" {
			registrations++
			_ = json.NewEncoder(w).Encode(activity.RegistrationResponse{Epoch: "platform-issued"})
			return
		}
		var report activity.Report
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Error(err)
		}
		reports = append(reports, report)
		w.WriteHeader(204)
	}))
	defer cp.Close()
	f := newWorkInventoryForwarder(cp.Client(), config{AgentName: "fixture", ControlPlaneURL: cp.URL}, "platform-pod")
	f.tokenPath = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f.tokenPath, []byte("fixture-private-observer"), 0600); err != nil {
		t.Fatal(err)
	}
	post := func(body any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "/work-inventory", bytes.NewReader(b))
		w := httptest.NewRecorder()
		f.ServeHTTP(w, r)
		return w.Code
	}
	if code := post(map[string]any{"podUID": "injected", "observedAt": time.Now(), "complete": true}); code != 400 {
		t.Fatalf("runtime identity accepted: %d", code)
	}
	for i := 0; i < 2; i++ {
		snapshot := activity.Snapshot{ObservedAt: time.Now(), Complete: true, Background: 1}
		if code := post(snapshot); code != 204 {
			t.Fatalf("valid snapshot: %d", code)
		}
	}
	if registrations != 1 || len(reports) != 2 {
		t.Fatalf("registrations=%d reports=%d", registrations, len(reports))
	}
	for i, r := range reports {
		if r.PodUID != "platform-pod" || r.Epoch != "platform-issued" || r.Sequence != int64(i+1) || r.BootID == "" {
			t.Fatal("missing trusted envelope")
		}
	}
	old := activity.Snapshot{ObservedAt: time.Now().Add(-time.Minute), Complete: true}
	if code := post(old); code != 400 || len(reports) != 2 {
		t.Fatal("old snapshot was forwarded with renewed timestamp")
	}
}

func TestWorkInventorySubagentCounts(t *testing.T) {
	cases := []struct {
		name      string
		body      map[string]any
		wantCode  int
		wantField bool // forwarded report carries the subagent fields
	}{
		{"old reporter omits counts", map[string]any{"foreground": 2, "background": 1}, 204, false},
		{"subset counts forwarded", map[string]any{"foreground": 2, "background": 1, "foregroundSubagents": 1, "backgroundSubagents": 1}, 204, true},
		{"zero counts forwarded as known", map[string]any{"foreground": 1, "background": 0, "foregroundSubagents": 0, "backgroundSubagents": 0}, 204, true},
		{"foreground subset exceeded", map[string]any{"foreground": 1, "background": 3, "foregroundSubagents": 2, "backgroundSubagents": 0}, 400, false},
		{"background subset exceeded", map[string]any{"foreground": 3, "background": 1, "foregroundSubagents": 0, "backgroundSubagents": 2}, 400, false},
		{"negative count", map[string]any{"foreground": 1, "background": 1, "foregroundSubagents": -1, "backgroundSubagents": 0}, 400, false},
		{"only one count", map[string]any{"foreground": 1, "background": 1, "foregroundSubagents": 1}, 400, false},
		{"text is not a count", map[string]any{"foreground": 1, "background": 1, "foregroundSubagents": "Explore", "backgroundSubagents": 0}, 400, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var forwarded []string
			cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/internal/activity-observers/fixture/register" {
					_ = json.NewEncoder(w).Encode(activity.RegistrationResponse{Epoch: "platform-issued"})
					return
				}
				var raw map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
					t.Error(err)
				}
				_, fg := raw["foregroundSubagents"]
				_, bg := raw["backgroundSubagents"]
				if fg != bg {
					t.Error("subagent counts forwarded unpaired")
				}
				if fg {
					forwarded = append(forwarded, string(raw["foregroundSubagents"])+"/"+string(raw["backgroundSubagents"]))
				} else {
					forwarded = append(forwarded, "")
				}
				w.WriteHeader(204)
			}))
			defer cp.Close()
			f := newWorkInventoryForwarder(cp.Client(), config{AgentName: "fixture", ControlPlaneURL: cp.URL}, "platform-pod")
			f.tokenPath = filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(f.tokenPath, []byte("fixture-private-observer"), 0600); err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"observedAt": time.Now(), "lastWorkedAt": time.Now().Add(-time.Second), "complete": true, "needsInput": false}
			for k, v := range tc.body {
				body[k] = v
			}
			b, _ := json.Marshal(body)
			w := httptest.NewRecorder()
			f.ServeHTTP(w, httptest.NewRequest("POST", "/work-inventory", bytes.NewReader(b)))
			if w.Code != tc.wantCode {
				t.Fatalf("code=%d want %d", w.Code, tc.wantCode)
			}
			if tc.wantCode != 204 {
				if len(forwarded) != 0 {
					t.Fatalf("rejected inventory was forwarded: %v", forwarded)
				}
				return
			}
			if len(forwarded) != 1 || (forwarded[0] != "") == !tc.wantField {
				t.Fatalf("forwarded=%v wantField=%v", forwarded, tc.wantField)
			}
			if tc.wantField && forwarded[0] != string(mustJSON(tc.body["foregroundSubagents"]))+"/"+string(mustJSON(tc.body["backgroundSubagents"])) {
				t.Fatalf("forwarded counts %q", forwarded[0])
			}
		})
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
