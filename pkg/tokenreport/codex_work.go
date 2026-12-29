package tokenreport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/gorilla/websocket"
	"github.com/matty-v/kyber/pkg/activity"
)

// nativeActivityRPCError keeps machine-readable RPC failure identity private.
// Only the qualified pre-first-message response proves an empty turn history;
// an unsupported method or another invalid-request error remains incomplete.
type nativeActivityRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	method  string
}

func (e *nativeActivityRPCError) Error() string {
	return fmt.Sprintf("native activity method unavailable: %s", e.method)
}

// CodexWorkInventory reads the native daemon over WebSocket/Unix. It never
// resumes/subscribes/steers a thread or starts a model request. Thread status
// and the native background terminal inventory remain available after silence
// and after reporter reconnection; rollout JSONL is not a process registry.
func CodexWorkInventory(ctx context.Context, socketPath string) (activity.Snapshot, error) {
	observedAt := time.Now().UTC()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := websocket.Dialer{HandshakeTimeout: 3 * time.Second, NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}
	deadline, _ := ctx.Deadline()
	var c *websocket.Conn
	defer func() {
		if c != nil {
			c.Close()
		}
	}()
	id := 0
	// broken records that the connection can no longer carry a request: a
	// failed write or read (a read-limit violation closes the connection) or
	// a response stream that never produced the awaited id.
	broken := false
	call := func(method string, params, dst any) error {
		id++
		if err := c.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			broken = true
			return errors.New("native activity write failed")
		}
		for n := 0; n < 256; n++ {
			var response struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if c.ReadJSON(&response) != nil {
				broken = true
				return errors.New("native activity read failed")
			}
			if response.ID != id {
				continue
			}
			if len(response.Error) > 0 && string(response.Error) != "null" {
				var failure nativeActivityRPCError
				if json.Unmarshal(response.Error, &failure) != nil {
					return errors.New("native activity error invalid")
				}
				failure.method = method
				return &failure
			}
			if dst != nil && json.Unmarshal(response.Result, dst) != nil {
				return errors.New("native activity response invalid")
			}
			return nil
		}
		broken = true
		return errors.New("native activity notification limit exceeded")
	}
	// connect opens (or, after a failed turn-summary read, reopens) the
	// observer connection and performs the read-only handshake.
	connect := func() error {
		if c != nil {
			c.Close()
		}
		conn, _, err := d.DialContext(ctx, "ws://localhost/", nil)
		if err != nil {
			c = nil
			return errors.New("native activity socket unavailable")
		}
		c = conn
		broken = false
		c.SetReadLimit(codexReadLimit)
		_ = c.SetReadDeadline(deadline)
		_ = c.SetWriteDeadline(deadline)
		if err := call("initialize", map[string]any{"clientInfo": map[string]string{"name": "kyber_activity_observer", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true}}, nil); err != nil {
			return err
		}
		if c.WriteJSON(map[string]any{"method": "initialized", "params": map[string]any{}}) != nil {
			return errors.New("native activity initialization failed")
		}
		return nil
	}
	if err := connect(); err != nil {
		return activity.Snapshot{}, err
	}
	loaded := func() ([]string, error) {
		var ids []string
		cursor := ""
		for {
			var page struct {
				Data       []string `json:"data"`
				NextCursor *string  `json:"nextCursor"`
			}
			if err := call("thread/loaded/list", map[string]any{"cursor": nullableCursor(cursor), "limit": 100}, &page); err != nil {
				return nil, err
			}
			if page.Data == nil {
				return nil, errors.New("native thread page missing data")
			}
			ids = append(ids, page.Data...)
			if len(ids) > activity.MaxJobs {
				return nil, errors.New("native thread inventory exceeds limit")
			}
			if page.NextCursor == nil {
				break
			}
			if *page.NextCursor == "" || *page.NextCursor == cursor || len(page.Data) == 0 {
				return nil, errors.New("native thread pagination incomplete")
			}
			cursor = *page.NextCursor
		}
		slices.Sort(ids)
		if len(slices.Compact(slices.Clone(ids))) != len(ids) {
			return nil, errors.New("native thread inventory duplicated")
		}
		return ids, nil
	}
	ids, err := loaded()
	if err != nil {
		return activity.Snapshot{}, err
	}
	snapshot := activity.Snapshot{Complete: true}
	// summaries is cleared for the rest of this poll once a turn-summary read
	// fails, so a server that does not serve it costs one extra request.
	summaries := true
	for _, threadID := range ids {
		var thread struct {
			Thread struct {
				Ephemeral bool `json:"ephemeral"`
				Status    struct {
					Type  string   `json:"type"`
					Flags []string `json:"activeFlags"`
				} `json:"status"`
			} `json:"thread"`
		}
		if err := call("thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &thread); err != nil {
			return activity.Snapshot{}, err
		}
		// running: active with no native waiting flag. Whether that is
		// foreground work or an open async question is decided below, from
		// the same turn read that provides timing.
		running := false
		switch thread.Thread.Status.Type {
		case "active":
			waiting := false
			for _, flag := range thread.Thread.Status.Flags {
				if flag != "waitingOnApproval" && flag != "waitingOnUserInput" {
					return activity.Snapshot{}, errors.New("unknown native thread active flag")
				}
				waiting = true
			}
			if waiting {
				snapshot.NeedsInput = true
			} else {
				running = true
			}
		case "idle":
		default:
			return activity.Snapshot{}, errors.New("native thread status unavailable")
		}
		// Persistent turn timing catches work completed between polling ticks. Native
		// turn timing preserves its actual activity without treating metadata
		// edits, token samples or accepted goals as work.
		var history codexTurnPage
		asking := false
		// Native ephemeral threads explicitly do not support persisted turn
		// history. Their current status and background inventory are still
		// authoritative. Never substitute metadata updatedAt for work timing.
		if thread.Thread.Ephemeral {
			history.Data = make([]codexTurn, 0)
		} else {
			listed := false
			if running && summaries {
				// Codex reports an open async question (request_user_input_async)
				// as active with no flag, so the turn's item summary is the only
				// native evidence. It replaces the timing read for this thread
				// (same startedAt/completedAt), and is requested only here: an
				// idle or flagged thread never needs items. A summary carries
				// message text, hence the larger bounded read limit for this one
				// response. Any failure falls back to the plain timing read
				// below, which leaves the thread counted as foreground work.
				var summary codexTurnPage
				c.SetReadLimit(codexSummaryReadLimit)
				err := call("thread/turns/list", map[string]any{"threadId": threadID, "limit": 1, "itemsView": "summary"}, &summary)
				c.SetReadLimit(codexReadLimit)
				switch {
				case err == nil && summary.Data != nil:
					history, listed = summary, true
					asking = len(summary.Data) == 1 && summary.Data[0].awaitingAsyncAnswer()
				case broken:
					// An oversized response closed the connection. Reconnect
					// so the rest of the inventory is read exactly as before.
					summaries = false
					if err := connect(); err != nil {
						return activity.Snapshot{}, err
					}
				default:
					// Rejected (an older server without this view) or not a
					// turn page: the connection is intact.
					summaries = false
				}
			}
			if !listed {
				if err := call("thread/turns/list", map[string]any{"threadId": threadID, "limit": 1, "itemsView": "notLoaded"}, &history); err != nil {
					var failure *nativeActivityRPCError
					if thread.Thread.Status.Type != "idle" || !errors.As(err, &failure) || failure.Code != -32600 ||
						failure.Message != fmt.Sprintf("thread %s is not materialized yet; thread/turns/list is unavailable before first user message", threadID) {
						return activity.Snapshot{}, err
					}
					// This exact native response explicitly says there has never been
					// a user turn. Still require the current background inventory and
					// stable loaded-thread set below; do not infer idle from an error.
					history.Data = make([]codexTurn, 0)
				}
			}
		}
		if running {
			if asking {
				snapshot.NeedsInput = true
			} else {
				snapshot.Foreground++
			}
		}
		if history.Data == nil || len(history.Data) > 1 {
			return activity.Snapshot{}, errors.New("native turn timing incomplete")
		}
		for _, turn := range history.Data {
			stamp := turn.CompletedAt
			if stamp == nil {
				stamp = turn.StartedAt
			}
			if stamp != nil && *stamp > 0 {
				at := time.Unix(*stamp, 0).UTC()
				if at.After(time.Now().UTC()) {
					return activity.Snapshot{}, errors.New("native turn timing is in the future")
				}
				if !at.After(observedAt) && at.After(snapshot.LastWorkedAt) {
					snapshot.LastWorkedAt = at
				}
			}
		}
		cursor := ""
		seen := map[string]bool{}
		for {
			var page struct {
				Data []struct {
					ProcessID string `json:"processId"`
				} `json:"data"`
				NextCursor *string `json:"nextCursor"`
			}
			if err := call("thread/backgroundTerminals/list", map[string]any{"threadId": threadID, "cursor": nullableCursor(cursor), "limit": 100}, &page); err != nil {
				return activity.Snapshot{}, err
			}
			if page.Data == nil {
				return activity.Snapshot{}, errors.New("native job page missing data")
			}
			for _, job := range page.Data {
				if job.ProcessID == "" || seen[job.ProcessID] {
					return activity.Snapshot{}, errors.New("native job inventory incomplete")
				}
				seen[job.ProcessID] = true
				snapshot.Background++
			}
			if snapshot.Background > activity.MaxJobs {
				return activity.Snapshot{}, errors.New("native job inventory exceeds limit")
			}
			if page.NextCursor == nil {
				break
			}
			if *page.NextCursor == "" || *page.NextCursor == cursor || len(page.Data) == 0 {
				return activity.Snapshot{}, errors.New("native job pagination incomplete")
			}
			cursor = *page.NextCursor
		}
	}
	after, err := loaded()
	if err != nil {
		return activity.Snapshot{}, err
	}
	if !slices.Equal(ids, after) {
		return activity.Snapshot{}, errors.New("native threads changed during inventory")
	}
	snapshot.ObservedAt = observedAt
	return snapshot, nil
}

// Read limits for one native response. A turn summary carries message text,
// so it gets a larger bound; exceeding it closes the connection and the
// caller reconnects and reads timing without items.
const (
	codexReadLimit        = 1 << 20
	codexSummaryReadLimit = 8 << 20
)

// codexTurn is the part of a native turn the inventory reads. Status and
// Items stay raw so an unexpected shape cannot fail the timing decode.
type codexTurn struct {
	CompletedAt *int64          `json:"completedAt"`
	StartedAt   *int64          `json:"startedAt"`
	Status      json.RawMessage `json:"status"`
	Items       json.RawMessage `json:"items"`
}

type codexTurnPage struct {
	Data []codexTurn `json:"data"`
}

// awaitingAsyncAnswer reports whether an in-progress turn's last async
// question still has a question without an operator message after it
// (observed on Codex 0.179.0: the question is an agentMessage item with
// delivery "async" and a non-empty questions array; each answer is a later
// userMessage item). Codex takes the answers to a several-question call one
// at a time, one userMessage each, so the turn keeps waiting until as many
// userMessage items follow the question as it has questions: after the
// first of two answers it is still waiting for the second.
//
// What the count cannot see: a message the operator types instead of
// answering closes the whole question in Codex's TUI, yet is one userMessage
// like an answer. For a several-question call this function then keeps
// reporting a wait until the turn ends or another question is asked. Telling
// the two apart would need the message text, which this path must not read.
//
// Activity contract (docs/design/2026-11-22-agent-activity.md): the activity
// path carries no prompt-derived text. Only each item's type, delivery and
// the NUMBER of elements in questions are decoded; the elements stay raw
// bytes that are counted and dropped. Message and question text is never
// decoded into a string, stored, logged or returned, and this boolean is all
// that leaves. Anything unrecognised is false, which counts the thread as
// foreground work, never as idle.
func (t codexTurn) awaitingAsyncAnswer() bool {
	if string(t.Status) != `"inProgress"` {
		return false
	}
	var items []struct {
		Type      string            `json:"type"`
		Delivery  *string           `json:"delivery"`
		Questions []json.RawMessage `json:"questions"`
	}
	if json.Unmarshal(t.Items, &items) != nil {
		return false
	}
	owed := 0 // answers the last async question is still waiting for
	for _, item := range items {
		switch item.Type {
		case "agentMessage":
			if item.Delivery != nil && *item.Delivery == "async" && len(item.Questions) > 0 {
				owed = len(item.Questions)
			}
		case "userMessage":
			if owed > 0 {
				owed--
			}
		}
	}
	return owed > 0
}

func nullableCursor(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// RunCodexWorkReporter sends newly collected complete inventories only. On a
// failed native read it sends an explicit incomplete sample rather than
// replaying the previous snapshot with a fresh observation time.
func RunCodexWorkReporter(ctx context.Context, socketPath, sidecarURL string) {
	client := &http.Client{Timeout: 5 * time.Second}
	ticker := time.NewTicker(activity.ObservationInterval)
	defer ticker.Stop()
	var lastWorked time.Time
	for {
		snapshot, err := CodexWorkInventory(ctx, socketPath)
		if err != nil {
			snapshot = activity.Snapshot{ObservedAt: time.Now().UTC(), Complete: false}
		}
		if snapshot.Foreground > 0 || snapshot.Background > 0 {
			lastWorked = snapshot.ObservedAt
		}
		if snapshot.LastWorkedAt.After(lastWorked) {
			lastWorked = snapshot.LastWorkedAt
		}
		snapshot.LastWorkedAt = lastWorked
		_ = postWorkSnapshot(ctx, client, sidecarURL, snapshot)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
