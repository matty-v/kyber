package tokenreport

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/matty-v/kyber/pkg/activity"
)

func TestCodexWorkInventoryNativeReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name, state            string
		flags                  []string
		jobs                   int
		fail                   bool
		historyFailure         string
		emptyHistory           bool
		ephemeral              bool
		foreground, background int32
		input                  bool
	}{
		{name: "active ephemeral thread", state: "active", ephemeral: true, emptyHistory: true, foreground: 1},
		{name: "idle ephemeral with background", state: "idle", ephemeral: true, emptyHistory: true, jobs: 1, background: 1},
		{name: "idle ephemeral", state: "idle", ephemeral: true, emptyHistory: true},
		{name: "foreground and silent jobs", state: "active", jobs: 2, foreground: 1, background: 2},
		{name: "idle with silent job", state: "idle", jobs: 1, background: 1},
		{name: "fast turn completed between polls", state: "idle"},
		{name: "approval", state: "active", flags: []string{"waitingOnApproval"}, input: true},
		{name: "unsupported job API", state: "idle", fail: true},
		{name: "unmaterialized idle thread", state: "idle", historyFailure: "unmaterialized", emptyHistory: true},
		{name: "active unmaterialized is incomplete", state: "active", historyFailure: "unmaterialized", fail: true},
		{name: "unsupported history is incomplete", state: "idle", historyFailure: "unsupported", fail: true},
		{name: "another thread history is incomplete", state: "idle", historyFailure: "wrong-thread", fail: true},
		{name: "unrelated invalid history request is incomplete", state: "idle", historyFailure: "other", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "native.sock")
			completedAt := time.Now().Add(-time.Second).Truncate(time.Second)
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close()
				for {
					var req struct {
						ID     int    `json:"id"`
						Method string `json:"method"`
					}
					if c.ReadJSON(&req) != nil {
						return
					}
					if req.Method == "initialized" {
						continue
					}
					var result any
					switch req.Method {
					case "initialize":
						result = map[string]any{}
					case "thread/loaded/list":
						result = map[string]any{"data": []string{"main"}, "nextCursor": nil}
					case "thread/read":
						result = map[string]any{"thread": map[string]any{"ephemeral": tc.ephemeral, "status": map[string]any{"type": tc.state, "activeFlags": tc.flags}}}
					case "thread/turns/list":
						if tc.ephemeral {
							t.Error("ephemeral thread queried unsupported persisted history")
						}
						if tc.historyFailure != "" {
							code, message := -32600, "different invalid request"
							if tc.historyFailure == "unmaterialized" {
								message = "thread main is not materialized yet; thread/turns/list is unavailable before first user message"
							}
							if tc.historyFailure == "wrong-thread" {
								message = "thread other is not materialized yet; thread/turns/list is unavailable before first user message"
							}
							if tc.historyFailure == "unsupported" {
								code = -32601
								message = "unsupported"
							}
							_ = c.WriteJSON(map[string]any{"id": req.ID, "error": map[string]any{"code": code, "message": message}})
							continue
						}
						result = map[string]any{"data": []map[string]any{{"completedAt": completedAt.Unix()}}}
					case "thread/backgroundTerminals/list":
						if tc.fail {
							_ = c.WriteJSON(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "unsupported"}})
							continue
						}
						jobs := make([]map[string]string, tc.jobs)
						for i := range jobs {
							jobs[i] = map[string]string{"processId": strconv.Itoa(i + 1), "command": "must-never-escape"}
						}
						result = map[string]any{"data": jobs, "nextCursor": nil}
					default:
						t.Errorf("mutating or unexpected native method %s", req.Method)
						return
					}
					if c.WriteJSON(map[string]any{"id": req.ID, "result": result}) != nil {
						return
					}
				}
			})}
			go func() { _ = server.Serve(listener) }()
			defer server.Close()
			got, err := CodexWorkInventory(context.Background(), socket)
			if tc.fail {
				if err == nil || got.Complete {
					t.Fatal("unsupported native API claimed complete")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.emptyHistory {
				completedAt = time.Time{}
			}
			if !got.Complete || got.Foreground != tc.foreground || got.Background != tc.background || got.NeedsInput != tc.input || !got.LastWorkedAt.Equal(completedAt) {
				t.Fatalf("snapshot=%+v", got)
			}
		})
	}
}

func TestHermesWorkInventoryProcessLifetimeAndFreshness(t *testing.T) {
	root := t.TempDir()
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat)[strings.LastIndex(string(stat), ")")+1:])
	ticks := fields[19]
	snapshot := activity.Snapshot{ObservedAt: time.Now().UTC(), Complete: true, Foreground: 1, Background: 2}
	path := filepath.Join(root, strconv.Itoa(os.Getpid())+"-"+ticks+".json")
	write := func(snapshot activity.Snapshot, pod string) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"version": 1, "pid": os.Getpid(), "startTicks": ticks, "podUID": pod, "snapshot": snapshot})
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(snapshot, "pod")
	got, err := HermesWorkInventory(root, "pod")
	if err != nil || got.Foreground != 1 || got.Background != 2 || !got.Complete || !got.ObservedAt.Equal(snapshot.ObservedAt) {
		t.Fatalf("snapshot=%+v err=%v", got, err)
	}
	deadPath := filepath.Join(root, "2147483647-1.json")
	deadSource := map[string]any{"version": 1, "pid": 2147483647, "startTicks": "1", "podUID": "pod", "snapshot": activity.Snapshot{ObservedAt: time.Now(), Complete: true, Background: 1}}
	deadData, _ := json.Marshal(deadSource)
	if err := os.WriteFile(deadPath, deadData, 0600); err != nil {
		t.Fatal(err)
	}
	if gap, err := HermesWorkInventory(root, "pod"); err != nil || gap.Complete {
		t.Fatalf("lost publisher's background work became idle: %+v %v", gap, err)
	}
	deadSource["closed"] = true
	deadSource["snapshot"] = activity.Snapshot{ObservedAt: time.Now(), Complete: true}
	deadData, _ = json.Marshal(deadSource)
	if err := os.WriteFile(deadPath, deadData, 0600); err != nil {
		t.Fatal(err)
	}
	if closed, err := HermesWorkInventory(root, "pod"); err != nil || !closed.Complete {
		t.Fatalf("verified clean closure not accepted: %+v %v", closed, err)
	}
	write(snapshot, "previous-pod")
	if _, err := HermesWorkInventory(root, "pod"); err == nil {
		t.Fatal("old pod publisher accepted")
	}
	snapshot.ObservedAt = time.Now().Add(-time.Minute)
	write(snapshot, "pod")
	if _, err := HermesWorkInventory(root, "pod"); err == nil {
		t.Fatal("frozen publisher became idle/working")
	}
}

func TestClaudeWorkInventorySubagentCounts(t *testing.T) {
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	ticks := strings.Fields(string(stat)[strings.LastIndex(string(stat), ")")+1:])[19]
	n := func(v int32) *int32 { return &v }
	type publisher struct {
		closed   bool
		snapshot activity.Snapshot
	}
	live := func(fg, bg int32, fgSub, bgSub *int32, complete bool) publisher {
		return publisher{snapshot: activity.Snapshot{ObservedAt: time.Now().UTC(), Complete: complete, Foreground: fg, Background: bg, ForegroundSubagents: fgSub, BackgroundSubagents: bgSub}}
	}
	cases := []struct {
		name             string
		self             publisher
		dead             *publisher
		wantFg, wantBg   int32
		wantKnown        bool
		wantFgS, wantBg2 int32
	}{
		{name: "counts pass through as subsets", self: live(3, 2, n(2), n(1), true), wantFg: 3, wantBg: 2, wantKnown: true, wantFgS: 2, wantBg2: 1},
		{name: "older helper omits counts", self: live(3, 2, nil, nil, true), wantFg: 3, wantBg: 2},
		{name: "incomplete inventory drops counts", self: live(3, 2, n(2), n(1), false), wantFg: 3, wantBg: 2},
		{name: "unclean lost publisher drops counts", self: live(1, 0, n(0), n(0), true), dead: &publisher{snapshot: activity.Snapshot{ObservedAt: time.Now(), Complete: true, Background: 1, ForegroundSubagents: n(0), BackgroundSubagents: n(1)}}, wantFg: 1},
		{name: "clean closed publisher keeps counts", self: live(1, 1, n(0), n(1), true), dead: &publisher{closed: true, snapshot: activity.Snapshot{ObservedAt: time.Now(), Complete: true}}, wantFg: 1, wantBg: 1, wantKnown: true, wantBg2: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(pid int, ticks string, p publisher) {
				data, _ := json.Marshal(map[string]any{"version": 1, "pid": pid, "startTicks": ticks, "podUID": "pod", "closed": p.closed, "snapshot": p.snapshot})
				if err := os.WriteFile(filepath.Join(root, strconv.Itoa(pid)+"-"+ticks+".json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(os.Getpid(), ticks, tc.self)
			if tc.dead != nil {
				write(2147483647, "1", *tc.dead)
			}
			got, err := ClaudeWorkInventory(root, "pod")
			if err != nil || got.Foreground != tc.wantFg || got.Background != tc.wantBg {
				t.Fatalf("totals changed: %+v err=%v", got, err)
			}
			if known := got.ForegroundSubagents != nil && got.BackgroundSubagents != nil; known != tc.wantKnown || (!known && (got.ForegroundSubagents != nil || got.BackgroundSubagents != nil)) {
				t.Fatalf("subagent counts known=%v want %v: %+v", known, tc.wantKnown, got)
			}
			if tc.wantKnown && (*got.ForegroundSubagents != tc.wantFgS || *got.BackgroundSubagents != tc.wantBg2) {
				t.Fatalf("subagents=%d/%d want %d/%d", *got.ForegroundSubagents, *got.BackgroundSubagents, tc.wantFgS, tc.wantBg2)
			}
			if !got.Valid(time.Now().UTC()) {
				t.Fatalf("aggregate is not a valid snapshot: %+v", got)
			}
		})
	}
}

func TestPostWorkSnapshotFallsBackForOlderReceiver(t *testing.T) {
	n := func(v int32) *int32 { return &v }
	withCounts := activity.Snapshot{ObservedAt: time.Now().UTC(), Complete: true, Foreground: 2, ForegroundSubagents: n(1), BackgroundSubagents: n(0)}
	cases := []struct {
		name      string
		strict    bool
		snapshot  activity.Snapshot
		wantPosts []bool // whether each post carried subagent fields
		wantErr   bool
	}{
		{"current receiver gets counts once", false, withCounts, []bool{true}, false},
		{"older receiver gets totals without counts", true, withCounts, []bool{true, false}, false},
		{"snapshot without counts is not retried", true, withCounts.WithoutSubagents(), []bool{false}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var posts []bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				carried := strings.Contains(string(body), "Subagents")
				posts = append(posts, carried)
				if tc.strict && carried {
					http.Error(w, "incomplete native inventory", 400)
					return
				}
				w.WriteHeader(204)
			}))
			defer srv.Close()
			err := postWorkSnapshot(context.Background(), srv.Client(), srv.URL, tc.snapshot)
			if (err != nil) != tc.wantErr || len(posts) != len(tc.wantPosts) {
				t.Fatalf("err=%v posts=%v", err, posts)
			}
			for i := range posts {
				if posts[i] != tc.wantPosts[i] {
					t.Fatalf("posts=%v want %v", posts, tc.wantPosts)
				}
			}
		})
	}
}
