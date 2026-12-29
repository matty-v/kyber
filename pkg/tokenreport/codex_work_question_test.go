package tokenreport

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/matty-v/kyber/pkg/activity"
)

// questionCanary stands in for every piece of prompt-derived text a turn
// summary carries. It must never leave CodexWorkInventory.
const questionCanary = "SYNTHETIC-PROMPT-TEXT-must-never-escape"

type codexFakeThread struct {
	flags     []string
	ephemeral bool
	// summary answers thread/turns/list with itemsView "summary": a result
	// value, a json.RawMessage sent verbatim as the result, or an error map.
	summary any
	// summaryError rejects the summary view with this RPC error.
	summaryError map[string]any
}

type codexFake struct {
	mu          sync.Mutex
	connections int
	views       []string // itemsView of each thread/turns/list, in order
}

func (f *codexFake) serve(t *testing.T, threads map[string]codexFakeThread, startedAt int64) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "native.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(threads))
	for id := range threads {
		ids = append(ids, id)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		f.mu.Lock()
		f.connections++
		f.mu.Unlock()
		for {
			var req struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
				Params struct {
					ThreadID  string `json:"threadId"`
					ItemsView string `json:"itemsView"`
				} `json:"params"`
			}
			if c.ReadJSON(&req) != nil {
				return
			}
			thread := threads[req.Params.ThreadID]
			var result any
			switch req.Method {
			case "initialized":
				continue
			case "initialize":
				result = map[string]any{}
			case "thread/loaded/list":
				result = map[string]any{"data": ids, "nextCursor": nil}
			case "thread/read":
				result = map[string]any{"thread": map[string]any{"ephemeral": thread.ephemeral, "status": map[string]any{"type": "active", "activeFlags": thread.flags}}}
			case "thread/turns/list":
				f.mu.Lock()
				f.views = append(f.views, req.Params.ItemsView)
				f.mu.Unlock()
				result = map[string]any{"data": []map[string]any{{"id": "turn", "status": "inProgress", "startedAt": startedAt, "completedAt": nil, "items": []any{}}}}
				if req.Params.ItemsView == "summary" {
					if thread.summaryError != nil {
						_ = c.WriteJSON(map[string]any{"id": req.ID, "error": thread.summaryError})
						continue
					}
					if thread.summary != nil {
						result = thread.summary
					}
				}
			case "thread/backgroundTerminals/list":
				result = map[string]any{"data": []any{}, "nextCursor": nil}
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
	t.Cleanup(func() { _ = server.Close() })
	return socket
}

func codexSummaryTurn(status string, startedAt int64, items ...map[string]any) map[string]any {
	turn := map[string]any{"id": "turn", "status": status, "startedAt": startedAt, "completedAt": nil, "items": items}
	if status == "completed" {
		turn["completedAt"] = startedAt
	}
	return map[string]any{"data": []any{turn}}
}

func codexUserItem() map[string]any {
	return map[string]any{"type": "userMessage", "id": "u", "content": []any{map[string]any{"type": "text", "text": questionCanary}}}
}

func codexAgentItem(delivery any, questions any) map[string]any {
	return map[string]any{"type": "agentMessage", "id": "call_synthetic", "delivery": delivery, "phase": "final_answer", "questions": questions, "text": questionCanary}
}

func codexAsked() []any {
	return []any{map[string]any{"id": "q", "title": questionCanary, "options": []any{map[string]any{"label": questionCanary}}}}
}

func TestCodexWorkInventoryAsyncQuestion(t *testing.T) {
	startedAt := time.Now().Add(-time.Minute).Truncate(time.Second).Unix()
	ask := codexAgentItem("async", codexAsked())
	// Two and three questions in one call: Codex takes one answer at a time.
	askTwo := codexAgentItem("async", append(codexAsked(), codexAsked()...))
	askThree := codexAgentItem("async", append(append(codexAsked(), codexAsked()...), codexAsked()...))
	oversized := json.RawMessage(`{"data":[{"status":"inProgress","startedAt":` + fmt.Sprint(startedAt) + `,"items":[{"type":"agentMessage","delivery":"async","questions":[{}],"text":"` +
		strings.Repeat("x", codexSummaryReadLimit) + `"}]}]}`)
	for _, tc := range []struct {
		name        string
		thread      codexFakeThread
		input       bool
		foreground  int32
		views       []string
		connections int
	}{
		{name: "async question open", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), ask)}, input: true, views: []string{"summary"}, connections: 1},
		{name: "answered by a later user message", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), ask, codexUserItem())},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "answered and replied", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), ask, codexUserItem(), codexAgentItem(nil, nil))},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "second question after an answer", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), ask, codexUserItem(), ask)},
			input: true, views: []string{"summary"}, connections: 1},
		{name: "two questions, none answered", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askTwo)},
			input: true, views: []string{"summary"}, connections: 1},
		{name: "two questions, the first answered", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askTwo, codexUserItem())},
			input: true, views: []string{"summary"}, connections: 1},
		{name: "two questions, the first answered and the model went on", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askTwo, codexUserItem(), codexAgentItem(nil, nil))},
			input: true, views: []string{"summary"}, connections: 1},
		{name: "two questions, both answered", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askTwo, codexUserItem(), codexAgentItem(nil, nil), codexUserItem())},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "two questions, more messages than questions", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askTwo, codexUserItem(), codexUserItem(), codexUserItem())},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "three questions, two answered", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askThree, codexUserItem(), codexUserItem())},
			input: true, views: []string{"summary"}, connections: 1},
		{name: "a later question replaces the count of an earlier one", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), askTwo, codexUserItem(), ask, codexUserItem())},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "a turn completed with an answer still owed", thread: codexFakeThread{summary: codexSummaryTurn("completed", startedAt, codexUserItem(), askTwo, codexUserItem())},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "turn completed", thread: codexFakeThread{summary: codexSummaryTurn("completed", startedAt, codexUserItem(), ask)}, foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "async delivery with empty questions", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), codexAgentItem("async", []any{}))},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "async delivery without questions", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), codexAgentItem("async", nil))},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "questions without async delivery", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexUserItem(), codexAgentItem(nil, codexAsked()))},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "no items", thread: codexFakeThread{}, foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "unknown item shapes", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, ask, map[string]any{"type": 7, "delivery": []any{questionCanary}})},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "questions of an unknown shape", thread: codexFakeThread{summary: codexSummaryTurn("inProgress", startedAt, codexAgentItem("async", questionCanary))},
			foreground: 1, views: []string{"summary"}, connections: 1},
		{name: "summary is not a turn page", thread: codexFakeThread{summary: map[string]any{"data": questionCanary}}, foreground: 1, views: []string{"summary", "notLoaded"}, connections: 1},
		{name: "summary without data", thread: codexFakeThread{summary: map[string]any{}}, foreground: 1, views: []string{"summary", "notLoaded"}, connections: 1},
		{name: "oversized summary", thread: codexFakeThread{summary: oversized}, foreground: 1, views: []string{"summary", "notLoaded"}, connections: 2},
		{name: "server rejects the summary view", thread: codexFakeThread{summaryError: map[string]any{"code": -32600, "message": "unknown variant `summary` " + questionCanary}},
			foreground: 1, views: []string{"summary", "notLoaded"}, connections: 1},
		{name: "approval flag", thread: codexFakeThread{flags: []string{"waitingOnApproval"}, summary: codexSummaryTurn("inProgress", startedAt, codexUserItem())},
			input: true, views: []string{"notLoaded"}, connections: 1},
		{name: "user input flag", thread: codexFakeThread{flags: []string{"waitingOnUserInput"}}, input: true, views: []string{"notLoaded"}, connections: 1},
		{name: "ephemeral thread is never read for items", thread: codexFakeThread{ephemeral: true}, foreground: 1, connections: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &codexFake{}
			got, err := CodexWorkInventory(context.Background(), fake.serve(t, map[string]codexFakeThread{"main": tc.thread}, startedAt))
			if err != nil {
				t.Fatal(err)
			}
			wantWorked := time.Unix(startedAt, 0).UTC()
			if tc.thread.ephemeral {
				wantWorked = time.Time{}
			}
			if !got.Complete || got.NeedsInput != tc.input || got.Foreground != tc.foreground || got.Background != 0 || !got.LastWorkedAt.Equal(wantWorked) {
				t.Fatalf("snapshot=%+v", got)
			}
			if !reflect.DeepEqual(fake.views, tc.views) || fake.connections != tc.connections {
				t.Fatalf("turn reads=%v connections=%d, want %v on %d", fake.views, fake.connections, tc.views, tc.connections)
			}
			if !got.Valid(time.Now().UTC()) {
				t.Fatalf("not a valid snapshot: %+v", got)
			}
			wire, _ := json.Marshal(got)
			if strings.Contains(string(wire), questionCanary) || strings.Contains(fmt.Sprintf("%+v", got), questionCanary) {
				t.Fatalf("prompt-derived text left the inventory: %s", wire)
			}
		})
	}
}

// A failed summary read costs one extra request and is not repeated for the
// other threads of the same poll; every thread is still counted.
func TestCodexWorkInventorySummaryFailureKeepsOtherThreads(t *testing.T) {
	startedAt := time.Now().Add(-time.Minute).Truncate(time.Second).Unix()
	oversized := json.RawMessage(`{"data":[{"text":"` + strings.Repeat("x", codexSummaryReadLimit) + `"}]}`)
	ask := codexSummaryTurn("inProgress", startedAt, codexUserItem(), codexAgentItem("async", codexAsked()))
	for _, tc := range []struct {
		name        string
		first       codexFakeThread
		connections int
	}{
		{"oversized", codexFakeThread{summary: oversized}, 2},
		{"rejected", codexFakeThread{summaryError: map[string]any{"code": -32602, "message": "invalid params"}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &codexFake{}
			got, err := CodexWorkInventory(context.Background(), fake.serve(t, map[string]codexFakeThread{"a": tc.first, "b": {summary: ask}}, startedAt))
			if err != nil {
				t.Fatal(err)
			}
			// Both threads fall back to today's reading: working, never idle.
			if !got.Complete || got.Foreground != 2 || got.NeedsInput {
				t.Fatalf("snapshot=%+v", got)
			}
			if want := []string{"summary", "notLoaded", "notLoaded"}; !reflect.DeepEqual(fake.views, want) || fake.connections != tc.connections {
				t.Fatalf("turn reads=%v connections=%d", fake.views, fake.connections)
			}
		})
	}
	t.Run("question beside foreground work", func(t *testing.T) {
		fake := &codexFake{}
		got, err := CodexWorkInventory(context.Background(), fake.serve(t, map[string]codexFakeThread{"a": {}, "b": {summary: ask}}, startedAt))
		if err != nil || !got.Complete || got.Foreground != 1 || !got.NeedsInput {
			t.Fatalf("snapshot=%+v err=%v", got, err)
		}
	})
}

// A failure after the fallback is still a coverage error, with no text.
func TestCodexWorkInventorySummaryFailureNeverLeaksOrIdles(t *testing.T) {
	message := "thread main is not materialized yet; thread/turns/list is unavailable before first user message"
	socket := filepath.Join(t.TempDir(), "native.sock")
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
			switch req.Method {
			case "initialized":
			case "initialize":
				_ = c.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{}})
			case "thread/loaded/list":
				_ = c.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{"data": []string{"main"}, "nextCursor": nil}})
			case "thread/read":
				_ = c.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"status": map[string]any{"type": "active", "activeFlags": []string{}}}}})
			default:
				_ = c.WriteJSON(map[string]any{"id": req.ID, "error": map[string]any{"code": -32600, "message": message + questionCanary}})
			}
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	got, err := CodexWorkInventory(context.Background(), socket)
	if err == nil || got.Complete || got != (activity.Snapshot{}) {
		t.Fatalf("an active thread without turn history was accepted: %+v %v", got, err)
	}
	if strings.Contains(err.Error(), questionCanary) || strings.Contains(err.Error(), "materialized") {
		t.Fatalf("error carries native text: %v", err)
	}
}

// The snapshot is the only thing the inventory returns. It has no field that
// could hold text: only counts, flags and times.
func TestActivitySnapshotCarriesNoText(t *testing.T) {
	typ := reflect.TypeOf(activity.Snapshot{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		kind := field.Type
		if kind.Kind() == reflect.Pointer {
			kind = kind.Elem()
		}
		switch {
		case kind.Kind() == reflect.Bool, kind.Kind() == reflect.Int32, kind == reflect.TypeOf(time.Time{}):
		default:
			t.Errorf("activity.Snapshot.%s is a %s: the activity path carries no prompt-derived text", field.Name, field.Type)
		}
	}
}
