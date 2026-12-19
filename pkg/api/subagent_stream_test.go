package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/matty-v/kyber/internal/testutil"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
)

// streamFake is an exec whose answer can change while a stream is open.
type streamFake struct {
	mu      sync.Mutex
	respond func(argv []string) (string, error)
	gate    chan struct{}
	execs   int
	active  atomic.Int32
}

func (f *streamFake) exec(ctx context.Context, pod, container string, argv []string, stdin io.Reader) ([]byte, []byte, error) {
	_, _ = io.Copy(io.Discard, stdin)
	f.active.Add(1)
	defer f.active.Add(-1)
	f.mu.Lock()
	f.execs++
	respond, gate := f.respond, f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	out, err := respond(argv)
	return []byte(out), nil, err
}

func (f *streamFake) set(respond func(argv []string) (string, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.respond = respond
}

func (f *streamFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.execs
}

func constant(doc string) func([]string) (string, error) {
	return func([]string) (string, error) { return doc, nil }
}

// fastSubagentStreams shortens the stream intervals for one test. Callers
// must not run in parallel.
func fastSubagentStreams(t *testing.T, maxAge time.Duration) {
	t.Helper()
	old := subagentStreamTiming
	subagentStreamTiming.listPoll = 10 * time.Millisecond
	subagentStreamTiming.stepsPoll = 10 * time.Millisecond
	subagentStreamTiming.heartbeat = 40 * time.Millisecond
	subagentStreamTiming.maxAge = maxAge
	subagentStreamTiming.writeLimit = 5 * time.Second
	t.Cleanup(func() { subagentStreamTiming = old })
}

// streamServer serves the full handler chain (authentication, the audit
// writer, the live-operator guard) over real HTTP, so flushing and client
// disconnects behave as in production.
func streamServer(t *testing.T, fake *streamFake, objs ...client.Object) (*Server, *httptest.Server) {
	t.Helper()
	s, h := subagentServer(t, nil, objs...)
	s.SubagentExec = fake.exec
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return s, srv
}

type ndjsonStream struct {
	resp   *http.Response
	lines  chan map[string]any
	cancel context.CancelFunc
}

func dialSubagentStream(t *testing.T, srv *httptest.Server, path string) *ndjsonStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+subagentTestKey)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	st := &ndjsonStream{resp: resp, lines: make(chan map[string]any, 256), cancel: cancel}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("stream open: %d %s", resp.StatusCode, body)
	}
	go func() {
		defer close(st.lines)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for sc.Scan() {
			var line map[string]any
			if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
				line = map[string]any{"type": "UNPARSEABLE", "raw": sc.Text()}
			}
			st.lines <- line
		}
	}()
	return st
}

func (st *ndjsonStream) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case line, ok := <-st.lines:
		if !ok {
			t.Fatal("stream closed early")
		}
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("no stream line within 5s")
	}
	return nil
}

// nextNot returns the next line whose type is not skip.
func (st *ndjsonStream) nextNot(t *testing.T, skip string) map[string]any {
	t.Helper()
	for {
		if line := st.next(t); line["type"] != skip {
			return line
		}
	}
}

func (st *ndjsonStream) expectClosed(t *testing.T) {
	t.Helper()
	select {
	case line, ok := <-st.lines:
		if ok {
			t.Fatalf("line after end: %v", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream not closed after its end line")
	}
}

func agentPod(t *testing.T, s *Server) *corev1.Pod {
	t.Helper()
	pod := &corev1.Pod{}
	if err := s.K8sClient.Get(context.Background(), types.NamespacedName{Name: "agent-alpha", Namespace: "kyber-system"}, pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

func expireSubagentCache(s *Server) {
	s.subagentReads.mu.Lock()
	defer s.subagentReads.mu.Unlock()
	s.subagentReads.cache = nil
}

func TestSubagentListStream(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	fake := &streamFake{respond: constant(sampleListDoc)}
	s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))

	st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents?stream=1")
	for header, want := range map[string]string{
		"Content-Type":           "application/x-ndjson",
		"Cache-Control":          "private, no-store, no-transform",
		"X-Accel-Buffering":      "no",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := st.resp.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}

	// The first line is the snapshot, the plain body plus "type".
	first := st.next(t)
	if first["type"] != "snapshot" || first["observedAt"] == "" {
		t.Fatalf("first line = %v", first)
	}
	expireSubagentCache(s)
	plain := subagentGet(srv.Config.Handler, subagentTestKey, "/api/v1/agents/alpha/subagents")
	var plainBody map[string]any
	if err := json.Unmarshal(plain.Body.Bytes(), &plainBody); err != nil {
		t.Fatal(err)
	}
	delete(first, "type")
	delete(first, "observedAt")
	delete(plainBody, "observedAt")
	if !reflect.DeepEqual(first, plainBody) {
		t.Fatalf("snapshot %v differs from the plain body %v", first, plainBody)
	}

	// Unchanged content: re-reads happen, but only heartbeats are sent, even
	// though every read has a new observedAt.
	execs := fake.count()
	for i := 0; i < 3; i++ {
		expireSubagentCache(s)
		if line := st.next(t); line["type"] != "heartbeat" || line["observedAt"] == "" {
			t.Fatalf("unchanged list sent %v", line)
		}
	}
	if fake.count() <= execs {
		t.Fatal("the stream stopped reading the pod")
	}

	// Changed content: a new snapshot.
	fake.set(constant(strings.Replace(sampleListDoc, `"toolCalls":9`, `"toolCalls":10`, 1)))
	expireSubagentCache(s)
	changed := st.nextNot(t, "heartbeat")
	rows, _ := changed["subagents"].([]any)
	if changed["type"] != "snapshot" || len(rows) != 1 || rows[0].(map[string]any)["toolCalls"] != float64(10) {
		t.Fatalf("change line = %v", changed)
	}

	// A failed read is an error line and the stream stays open.
	fake.set(func([]string) (string, error) { return "", errors.New("exec failed: PRIVATE") })
	expireSubagentCache(s)
	failed := st.nextNot(t, "heartbeat")
	detail, _ := failed["error"].(map[string]any)
	if failed["type"] != "error" || detail["code"] != "subagent_read_failed" || detail["message"] == "" {
		t.Fatalf("failure line = %v", failed)
	}
	fake.set(constant(strings.Replace(sampleListDoc, `"toolCalls":9`, `"toolCalls":11`, 1)))
	for line := st.next(t); line["type"] != "snapshot"; line = st.next(t) {
		if line["type"] == "end" {
			t.Fatalf("a failed read ended the stream: %v", line)
		}
	}

	// A timed-out read is also transient.
	fake.set(func([]string) (string, error) { return "", context.DeadlineExceeded })
	expireSubagentCache(s)
	for {
		line := st.next(t)
		if line["type"] == "error" {
			if line["error"].(map[string]any)["code"] != "subagent_read_timeout" {
				t.Fatalf("timeout line = %v", line)
			}
			break
		}
	}
	st.cancel()
}

func TestSubagentStreamEndReasons(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, s *Server)
		reason string
	}{
		{"pod deleted", func(t *testing.T, s *Server) {
			if err := s.K8sClient.Delete(ctx, agentPod(t, s)); err != nil {
				t.Fatal(err)
			}
		}, "agent_not_running"},
		{"pod stopped running", func(t *testing.T, s *Server) {
			pod := agentPod(t, s)
			pod.Status.Phase = corev1.PodFailed
			if err := s.K8sClient.Status().Update(ctx, pod); err != nil {
				t.Fatal(err)
			}
		}, "agent_not_running"},
		{"pod replaced", func(t *testing.T, s *Server) {
			if err := s.K8sClient.Delete(ctx, agentPod(t, s)); err != nil {
				t.Fatal(err)
			}
			if err := s.K8sClient.Create(ctx, subagentPod("alpha", "uid-2")); err != nil {
				t.Fatal(err)
			}
		}, "pod_replaced"},
		{"tailer removed", func(t *testing.T, s *Server) {
			pod := agentPod(t, s)
			pod.Spec.InitContainers = nil
			pod.Status.InitContainerStatuses = nil
			if err := s.K8sClient.Update(ctx, pod); err != nil {
				t.Fatal(err)
			}
		}, "subagent_reader_absent"},
		{"runtime no longer reports subagents", func(t *testing.T, s *Server) {
			agent := &kyberv1.Agent{}
			if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}, agent); err != nil {
				t.Fatal(err)
			}
			agent.Spec.Runtime = "codex"
			if err := s.K8sClient.Update(ctx, agent); err != nil {
				t.Fatal(err)
			}
		}, "runtime_unsupported"},
		{"agent deleted", func(t *testing.T, s *Server) {
			agent := &kyberv1.Agent{}
			if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: "alpha", Namespace: "kyber-system"}, agent); err != nil {
				t.Fatal(err)
			}
			if err := s.K8sClient.Delete(ctx, agent); err != nil {
				t.Fatal(err)
			}
		}, "agent_not_found"},
	} {
		for _, endpoint := range []string{"list", "steps"} {
			t.Run(tc.name+" ends the "+endpoint+" stream", func(t *testing.T) {
				fastSubagentStreams(t, time.Minute)
				fake := &streamFake{respond: func(argv []string) (string, error) {
					if argv[4] == "list" {
						return sampleListDoc, nil
					}
					if argv[6] == "0" {
						return `{"records":[{"type":"user"}],"nextCursor":64,"more":false,"omitted":0,"finished":false}`, nil
					}
					return `{"records":[],"nextCursor":64,"more":false,"omitted":0,"finished":false}`, nil
				}}
				s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
				path := "/api/v1/agents/alpha/subagents?stream=1"
				if endpoint == "steps" {
					path = "/api/v1/agents/alpha/subagents/ab/steps?stream=1"
				}
				st := dialSubagentStream(t, srv, path)
				st.next(t) // snapshot or steps
				tc.mutate(t, s)
				end := st.nextNot(t, "heartbeat")
				if end["type"] != "end" || end["reason"] != tc.reason {
					t.Fatalf("got %v, want end %s", end, tc.reason)
				}
				if _, hasCursor := end["nextCursor"]; hasCursor != (endpoint == "steps") {
					t.Fatalf("end line %v: nextCursor presence wrong for %s", end, endpoint)
				}
				st.expectClosed(t)
				waitFor(t, func() bool { return s.subagentReads.openStreams("alpha\x00"+endpoint) == 0 })
			})
		}
	}

	t.Run("max duration", func(t *testing.T) {
		fastSubagentStreams(t, 150*time.Millisecond)
		fake := &streamFake{respond: func(argv []string) (string, error) {
			if argv[4] == "list" {
				return sampleListDoc, nil
			}
			return `{"records":[],"nextCursor":512,"more":false,"omitted":0,"finished":false}`, nil
		}}
		_, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))

		list := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents?stream=1")
		if end := list.nextNot(t, "heartbeat"); end["type"] != "snapshot" {
			t.Fatalf("first = %v", end)
		}
		if end := list.nextNot(t, "heartbeat"); end["type"] != "end" || end["reason"] != "max_duration" {
			t.Fatalf("list end = %v", end)
		}
		list.expectClosed(t)

		steps := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents/ab/steps?after=512&stream=1")
		end := steps.nextNot(t, "heartbeat")
		if end["type"] != "end" || end["reason"] != "max_duration" || end["nextCursor"] != float64(512) {
			t.Fatalf("steps end = %v", end)
		}
		steps.expectClosed(t)
	})
}

func TestSubagentStepsStream(t *testing.T) {
	t.Run("catch-up, live tail, finished", func(t *testing.T) {
		fastSubagentStreams(t, time.Minute)
		var live atomic.Bool
		fake := &streamFake{respond: func(argv []string) (string, error) {
			switch after := argv[6]; {
			case after == "100":
				return `{"records":[{"n":1},{"n":2}],"nextCursor":200,"more":true,"omitted":0,"finished":false}`, nil
			case after == "200":
				return `{"records":[{"n":3}],"nextCursor":300,"more":true,"omitted":1,"finished":false}`, nil
			case after == "300" && !live.Load():
				return `{"records":[],"nextCursor":300,"more":false,"omitted":0,"finished":false}`, nil
			case after == "300":
				return `{"records":[{"n":4}],"nextCursor":400,"more":false,"omitted":0,"finished":false}`, nil
			case after == "400":
				return `{"records":[],"nextCursor":400,"more":false,"omitted":0,"finished":true}`, nil
			}
			return `{"error":"cursor_out_of_range"}`, nil
		}}
		_, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents/ab/steps?after=100&stream=1")

		for _, want := range []struct {
			n       int
			cursor  float64
			omitted float64
		}{{2, 200, 0}, {1, 300, 1}} {
			line := st.nextNot(t, "heartbeat")
			records, _ := line["records"].([]any)
			if line["type"] != "steps" || len(records) != want.n || line["nextCursor"] != want.cursor || line["omitted"] != want.omitted {
				t.Fatalf("catch-up line = %v, want %+v", line, want)
			}
		}
		// Caught up: nothing new means heartbeats only.
		if line := st.next(t); line["type"] != "heartbeat" {
			t.Fatalf("idle stream sent %v", line)
		}
		live.Store(true)
		line := st.nextNot(t, "heartbeat")
		if records, _ := line["records"].([]any); line["type"] != "steps" || len(records) != 1 || line["nextCursor"] != float64(400) {
			t.Fatalf("live line = %v", line)
		}
		end := st.nextNot(t, "heartbeat")
		if end["type"] != "end" || end["reason"] != "finished" || end["nextCursor"] != float64(400) {
			t.Fatalf("end = %v", end)
		}
		st.expectClosed(t)
	})

	t.Run("catch-up does not wait for the poll interval", func(t *testing.T) {
		fastSubagentStreams(t, time.Minute)
		subagentStreamTiming.stepsPoll = time.Hour
		subagentStreamTiming.heartbeat = time.Hour
		fake := &streamFake{respond: func(argv []string) (string, error) {
			n := 0
			_, _ = fmt.Sscan(argv[6], &n)
			if n >= 5 {
				return `{"records":[],"nextCursor":5,"more":false,"omitted":0,"finished":true}`, nil
			}
			return fmt.Sprintf(`{"records":[{"n":%d}],"nextCursor":%d,"more":true,"omitted":0,"finished":false}`, n, n+1), nil
		}}
		_, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents/ab/steps?stream=1")
		for i := 1; i <= 5; i++ {
			if line := st.next(t); line["type"] != "steps" || line["nextCursor"] != float64(i) {
				t.Fatalf("batch %d = %v", i, line)
			}
		}
		if end := st.next(t); end["type"] != "end" || end["reason"] != "finished" {
			t.Fatalf("end = %v", end)
		}
		st.expectClosed(t)
	})

	for _, tc := range []struct {
		name, reader, reason string
	}{
		{"pruned", `{"error":"pruned"}`, "subagent_pruned"},
		{"not found", `{"error":"not_found"}`, "subagent_not_found"},
		{"cursor out of range", `{"error":"cursor_out_of_range"}`, "cursor_out_of_range"},
		{"cursor not on a line", `{"error":"invalid_cursor"}`, "invalid_cursor"},
	} {
		t.Run(tc.name+" ends the stream", func(t *testing.T) {
			fastSubagentStreams(t, time.Minute)
			fake := &streamFake{respond: constant(tc.reader)}
			_, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents/ab/steps?after=7&stream=1")
			end := st.next(t)
			if end["type"] != "end" || end["reason"] != tc.reason || end["nextCursor"] != float64(7) {
				t.Fatalf("got %v, want end %s at 7", end, tc.reason)
			}
			st.expectClosed(t)
		})
	}

	t.Run("a failed read is transient", func(t *testing.T) {
		fastSubagentStreams(t, time.Minute)
		var fail atomic.Bool
		fail.Store(true)
		fake := &streamFake{respond: func([]string) (string, error) {
			if fail.Load() {
				return `{"error":"internal"}`, nil
			}
			return `{"records":[{"n":1}],"nextCursor":9,"more":false,"omitted":0,"finished":true}`, nil
		}}
		_, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents/ab/steps?stream=1")
		if line := st.next(t); line["type"] != "error" || line["error"].(map[string]any)["code"] != "subagent_read_failed" {
			t.Fatalf("got %v", line)
		}
		fail.Store(false)
		for line := st.next(t); line["type"] != "steps"; line = st.next(t) {
			if line["type"] == "end" {
				t.Fatalf("a failed read ended the stream: %v", line)
			}
		}
		if end := st.nextNot(t, "heartbeat"); end["type"] != "end" || end["reason"] != "finished" {
			t.Fatalf("end = %v", end)
		}
	})
}

func TestSubagentStreamDisconnectCleansUp(t *testing.T) {
	t.Run("idle between reads", func(t *testing.T) {
		fastSubagentStreams(t, time.Minute)
		fake := &streamFake{respond: constant(sampleListDoc)}
		s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		st := dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents?stream=1")
		st.next(t)
		if s.subagentReads.openStreams("alpha\x00list") != 1 {
			t.Fatal("the open stream is not counted")
		}
		st.cancel()
		waitFor(t, func() bool { return s.subagentReads.openStreams("alpha\x00list") == 0 })
	})

	for _, endpoint := range []string{"list", "steps"} {
		t.Run("during an exec on "+endpoint, func(t *testing.T) {
			fastSubagentStreams(t, time.Minute)
			fake := &streamFake{respond: constant(sampleListDoc), gate: make(chan struct{})} // never opens
			s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			path := "/api/v1/agents/alpha/subagents?stream=1"
			if endpoint == "steps" {
				path = "/api/v1/agents/alpha/subagents/ab/steps?stream=1"
			}
			st := dialSubagentStream(t, srv, path)
			waitFor(t, func() bool { return fake.active.Load() == 1 })
			st.cancel()
			// The handler returns, and the exec nobody waits for is cancelled
			// rather than left to run out its timeout.
			waitFor(t, func() bool {
				return s.subagentReads.openStreams("alpha\x00"+endpoint) == 0 && fake.active.Load() == 0 && s.subagentReads.inFlight() == 0
			})
		})
	}
}

func TestSubagentStreamCap(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	subagentStreamTiming.heartbeat = time.Hour
	fake := &streamFake{respond: func(argv []string) (string, error) {
		if argv[4] == "list" {
			return sampleListDoc, nil
		}
		return `{"records":[],"nextCursor":0,"more":false,"omitted":0,"finished":false}`, nil
	}}
	s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"), subagentAgent("beta", "claude-code"), subagentPod("beta", "uid-2"))
	open := make([]*ndjsonStream, 0, subagentStreamLimit)
	for i := 0; i < subagentStreamLimit; i++ {
		open = append(open, dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents?stream=1"))
	}

	over := func(path string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+subagentTestKey)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp := over("/api/v1/agents/alpha/subagents?stream=1")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), `"code":"subagent_stream_limit"`) || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("over the cap: %d %s", resp.StatusCode, body)
	}

	// The cap is per agent and per kind, and plain reads are not capped.
	dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents/ab/steps?stream=1").cancel()
	dialSubagentStream(t, srv, "/api/v1/agents/beta/subagents?stream=1").cancel()
	if rr := subagentGet(srv.Config.Handler, subagentTestKey, "/api/v1/agents/alpha/subagents"); rr.Code != http.StatusOK {
		t.Fatalf("plain read under a full stream cap: %d", rr.Code)
	}

	// Closing one frees its slot.
	open[0].cancel()
	waitFor(t, func() bool { return s.subagentReads.openStreams("alpha\x00list") == subagentStreamLimit-1 })
	dialSubagentStream(t, srv, "/api/v1/agents/alpha/subagents?stream=1")
}

func TestSubagentStreamIsAuditedOnce(t *testing.T) {
	auditRecords := func(s *Server) map[string]int {
		phases := map[string]int{}
		for _, rec := range s.SecurityAudit.(*testutil.SecurityAudit).Records() {
			if rec.Event.Action == string(ScopeTranscriptsRead) {
				phases[rec.Event.Phase]++
			}
		}
		return phases
	}
	for _, endpoint := range []string{"list", "steps"} {
		t.Run(endpoint, func(t *testing.T) {
			fastSubagentStreams(t, time.Minute)
			subagentStreamTiming.heartbeat = 2 * time.Millisecond
			fake := &streamFake{respond: func(argv []string) (string, error) {
				if argv[4] == "list" {
					return sampleListDoc, nil
				}
				return `{"records":[],"nextCursor":0,"more":false,"omitted":0,"finished":false}`, nil
			}}
			s, srv := streamServer(t, fake, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			path := "/api/v1/agents/alpha/subagents?stream=1"
			if endpoint == "steps" {
				path = "/api/v1/agents/alpha/subagents/ab/steps?stream=1"
			}
			st := dialSubagentStream(t, srv, path)
			// Lines arrive while the request is still open: the audit writer
			// passes each flush through.
			for i := 0; i < 50; i++ {
				st.next(t)
				expireSubagentCache(s) // so the list stream re-reads the pod too
			}
			if fake.count() < 2 {
				t.Fatalf("only %d reads during the stream", fake.count())
			}
			st.cancel()
			waitFor(t, func() bool { return auditRecords(s)["completion"] == 1 })
			time.Sleep(50 * time.Millisecond)
			if got := auditRecords(s); !reflect.DeepEqual(got, map[string]int{"authorization": 1, "completion": 1}) {
				t.Fatalf("audit records for one stream = %v, want one authorization and one completion", got)
			}
		})
	}
}

func TestSubagentStreamParameterAndPreconditions(t *testing.T) {
	fastSubagentStreams(t, time.Minute)
	for _, tc := range []struct {
		name     string
		objs     []client.Object
		path     string
		want     int
		wantBody string
		wantCode string
	}{
		{"unsupported runtime answers plain JSON", []client.Object{subagentAgent("alpha", "codex"), subagentPod("alpha", "uid-1")},
			"/api/v1/agents/alpha/subagents?stream=1", http.StatusOK, `{"supported":false,"reason":"not_reported_by_runtime"}`, ""},
		{"unsupported runtime steps answers plain JSON", []client.Object{subagentAgent("alpha", "hermes"), subagentPod("alpha", "uid-1")},
			"/api/v1/agents/alpha/subagents/ab/steps?stream=1", http.StatusOK, `{"supported":false,"reason":"not_reported_by_runtime"}`, ""},
		{"no pod is a plain error", []client.Object{subagentAgent("alpha", "claude-code")},
			"/api/v1/agents/alpha/subagents?stream=1", http.StatusConflict, "", "agent_not_running"},
		{"bad stream value", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")},
			"/api/v1/agents/alpha/subagents?stream=yes", http.StatusBadRequest, "", "invalid_stream"},
		{"bad cursor before streaming", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")},
			"/api/v1/agents/alpha/subagents/ab/steps?after=x&stream=1", http.StatusBadRequest, "", "invalid_cursor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &streamFake{respond: constant(sampleListDoc)}
			s, _ := subagentServer(t, nil, tc.objs...)
			s.SubagentExec = fake.exec
			rr := subagentGet(s.BuildHandler(), subagentTestKey, tc.path)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("Content-Type %q: answered as a stream", ct)
			}
			if tc.wantBody != "" && strings.TrimSpace(rr.Body.String()) != tc.wantBody {
				t.Fatalf("body %s", rr.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("body %s, want %s", rr.Body.String(), tc.wantCode)
			}
			if fake.count() != 0 {
				t.Fatal("the pod was read")
			}
		})
	}

	t.Run("denied before any read", func(t *testing.T) {
		fake := &streamFake{respond: constant(sampleListDoc)}
		s, _ := subagentServer(t, nil, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		s.SubagentExec = fake.exec
		h := s.BuildHandler()
		for _, key := range []string{"logs-key", ""} {
			rr := subagentGet(h, key, "/api/v1/agents/alpha/subagents?stream=1")
			if rr.Code != http.StatusForbidden && rr.Code != http.StatusUnauthorized {
				t.Fatalf("key %q: %d", key, rr.Code)
			}
		}
		if fake.count() != 0 {
			t.Fatal("the pod was read for a denied stream")
		}
	})
}
