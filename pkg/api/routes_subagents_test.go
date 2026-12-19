package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes"
	"github.com/matty-v/kyber/pkg/subagents"
)

const subagentTestKey = "subagent-test-key"

var subagentPodStart = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

type subagentExecCall struct {
	pod, container string
	argv           []string
	stdin          string
	deadline       bool
}

type fakeSubagentExec struct {
	mu      sync.Mutex
	calls   []subagentExecCall
	stdout  string
	stderr  string
	err     error
	gate    chan struct{} // when set, each exec waits for it
	active  atomic.Int32
	maxSeen atomic.Int32
	respond func(argv []string) string
}

func (f *fakeSubagentExec) exec(ctx context.Context, pod, container string, argv []string, stdin io.Reader) ([]byte, []byte, error) {
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		m := f.maxSeen.Load()
		if n <= m || f.maxSeen.CompareAndSwap(m, n) {
			break
		}
	}
	body, _ := io.ReadAll(stdin)
	_, hasDeadline := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, subagentExecCall{pod: pod, container: container, argv: argv, stdin: string(body), deadline: hasDeadline})
	f.mu.Unlock()
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	out := f.stdout
	if f.respond != nil {
		out = f.respond(argv)
	}
	return []byte(out), []byte(f.stderr), f.err
}

func (f *fakeSubagentExec) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func subagentAgent(name, runtimeID string) *kyberv1.Agent {
	return &kyberv1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kyber-system"},
		Spec:       kyberv1.AgentSpec{Runtime: runtimeID, Machine: "worker-1"},
		Status:     kyberv1.AgentStatus{Phase: kyberv1.AgentPhaseRunning},
	}
}

func subagentPod(name string, uid types.UID) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-" + name, Namespace: "kyber-system", UID: uid},
		Spec: corev1.PodSpec{
			Containers:     []corev1.Container{{Name: "agent"}},
			InitContainers: []corev1.Container{{Name: subagents.ContainerName}},
		},
		Status: corev1.PodStatus{
			Phase:                 corev1.PodRunning,
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "agent", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(subagentPodStart)}}}},
			InitContainerStatuses: []corev1.ContainerStatus{{Name: subagents.ContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
}

func subagentServer(t *testing.T, exec *fakeSubagentExec, objs ...client.Object) (*Server, http.Handler) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := kyberv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	s := &Server{
		SecurityAudit: testutil.NewSecurityAudit(),
		APIKey:        subagentTestKey,
		Namespace:     "kyber-system",
		K8sClient:     fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build(),
		Callers: []ScopedCaller{
			{Name: "reader", Key: "reader-key", PrincipalID: "principal_reader", TenantID: "tenant_fixture", CredentialID: "credential_reader", CredentialGeneration: 1, Scopes: []string{"transcripts:read"}, AgentResources: []string{"kyber-system/alpha"}},
			{Name: "logs", Key: "logs-key", PrincipalID: "principal_logs", TenantID: "tenant_fixture", CredentialID: "credential_logs", CredentialGeneration: 1, Scopes: []string{"logs:read", "agents:exec"}, AgentResources: []string{"kyber-system/alpha"}},
		},
	}
	if exec != nil {
		s.SubagentExec = exec.exec
	}
	return s, s.BuildHandler()
}

func subagentGet(h http.Handler, key, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

const sampleListDoc = `{"turnStartedAt":"2026-12-19T09:10:00.000Z","harnessStartedAt":"2026-12-19T09:00:00.000Z","truncated":false,"subagents":[{"id":"a1b2","type":"Explore","task":"find the retry counter","depth":0,"startedAt":"2026-12-19T09:11:00.000Z","lastActivityAt":"2026-12-19T09:12:00.000Z","toolCalls":9,"state":"running"}]}`

const sampleStepsDoc = `{"records":[{"type":"user","isSidechain":true,"message":{"content":"x"}},{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read"}]}}],"nextCursor":4096,"more":false,"omitted":0,"finished":true}`

func TestSubagentsListAndStepsHappyPath(t *testing.T) {
	exec := &fakeSubagentExec{respond: func(argv []string) string {
		if argv[4] == "list" {
			return sampleListDoc
		}
		return sampleStepsDoc
	}}
	_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))

	rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents")
	if rr.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Error("subagent rows are cacheable")
	}
	var list struct {
		Supported  bool   `json:"supported"`
		ObservedAt string `json:"observedAt"`
		subagents.List
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if !list.Supported || len(list.Subagents) != 1 || list.Subagents[0].ToolCalls != 9 || *list.Subagents[0].Task != "find the retry counter" || list.ObservedAt == "" {
		t.Fatalf("list body = %s", rr.Body.String())
	}
	call := exec.calls[0]
	wantArgv := subagents.ListArgv(subagentPodStart.UnixMilli())
	if call.pod != "agent-alpha" || call.container != "transcript-tailer" || strings.Join(call.argv, " ") != strings.Join(wantArgv, " ") || call.stdin != subagents.HelperScript || !call.deadline {
		t.Fatalf("exec call = pod %q container %q argv %v deadline %v stdinIsHelper %v", call.pod, call.container, call.argv, call.deadline, call.stdin == subagents.HelperScript)
	}

	rr = subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents/a1b2/steps?after=2048")
	if rr.Code != http.StatusOK {
		t.Fatalf("steps: %d %s", rr.Code, rr.Body.String())
	}
	var steps struct {
		Supported bool `json:"supported"`
		subagents.Steps
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &steps); err != nil {
		t.Fatal(err)
	}
	if !steps.Supported || len(steps.Records) != 2 || steps.NextCursor != 4096 || !steps.Finished {
		t.Fatalf("steps body = %s", rr.Body.String())
	}
	if !strings.Contains(string(steps.Records[1]), `"tool_use"`) {
		t.Errorf("records were not passed through: %s", steps.Records[1])
	}
	if got := exec.calls[1].argv; strings.Join(got[4:], " ") != "steps a1b2 2048" {
		t.Errorf("steps argv tail = %v", got[4:])
	}
}

func TestSubagentsPermissionParityWithTranscripts(t *testing.T) {
	for _, tc := range []struct {
		name, key, path string
		want            int
	}{
		{"no credential", "", "/api/v1/agents/alpha/subagents", http.StatusUnauthorized},
		{"no credential on steps", "", "/api/v1/agents/alpha/subagents/ab/steps", http.StatusUnauthorized},
		{"transcripts:read on the Agent", "reader-key", "/api/v1/agents/alpha/subagents", http.StatusOK},
		{"transcripts:read on steps", "reader-key", "/api/v1/agents/alpha/subagents/ab/steps", http.StatusOK},
		{"transcripts:read on another Agent", "reader-key", "/api/v1/agents/beta/subagents", http.StatusForbidden},
		{"transcripts:read on another Agent's steps", "reader-key", "/api/v1/agents/beta/subagents/ab/steps", http.StatusForbidden},
		{"logs and exec do not grant rows", "logs-key", "/api/v1/agents/alpha/subagents", http.StatusForbidden},
		{"logs and exec do not grant steps", "logs-key", "/api/v1/agents/alpha/subagents/ab/steps", http.StatusForbidden},
		{"malformed id is not delegated", "reader-key", "/api/v1/agents/alpha/subagents/AB/steps", http.StatusForbidden},
		{"unknown subpath is not delegated", "reader-key", "/api/v1/agents/alpha/subagents/ab/meta", http.StatusForbidden},
		{"administrator", subagentTestKey, "/api/v1/agents/alpha/subagents", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{respond: func(argv []string) string {
				if argv[4] == "list" {
					return sampleListDoc
				}
				return sampleStepsDoc
			}}
			_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"), subagentAgent("beta", "claude-code"), subagentPod("beta", "uid-2"))
			rr := subagentGet(h, tc.key, tc.path)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.want != http.StatusOK && exec.count() != 0 {
				t.Fatal("the pod was read before authorization")
			}
		})
	}
}

func TestSubagentsRuntimeGatingAndPodState(t *testing.T) {
	noTailer := subagentPod("alpha", "uid-1")
	noTailer.Spec.InitContainers = nil
	noTailer.Status.InitContainerStatuses = nil
	tailerDown := subagentPod("alpha", "uid-1")
	tailerDown.Status.InitContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	pending := subagentPod("alpha", "uid-1")
	pending.Status.Phase = corev1.PodPending
	legacyTailer := subagentPod("alpha", "uid-1")
	legacyTailer.Spec.InitContainers = nil
	legacyTailer.Status.InitContainerStatuses = nil
	legacyTailer.Spec.Containers = append(legacyTailer.Spec.Containers, corev1.Container{Name: subagents.ContainerName})
	legacyTailer.Status.ContainerStatuses = append(legacyTailer.Status.ContainerStatuses, corev1.ContainerStatus{Name: subagents.ContainerName, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}})

	for _, tc := range []struct {
		name     string
		objs     []client.Object
		path     string
		noExec   bool
		want     int
		wantCode string
	}{
		{"unknown agent", nil, "/api/v1/agents/alpha/subagents", false, http.StatusNotFound, "not_found"},
		{"codex is not reported", []client.Object{subagentAgent("alpha", "codex"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents", false, http.StatusOK, ""},
		{"hermes steps are not reported", []client.Object{subagentAgent("alpha", "hermes"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents/ab/steps", false, http.StatusOK, ""},
		{"no pod", []client.Object{subagentAgent("alpha", "claude-code")}, "/api/v1/agents/alpha/subagents", false, http.StatusConflict, "agent_not_running"},
		{"pod not running", []client.Object{subagentAgent("alpha", "claude-code"), pending}, "/api/v1/agents/alpha/subagents", false, http.StatusConflict, "agent_not_running"},
		{"no tailer", []client.Object{subagentAgent("alpha", "claude-code"), noTailer}, "/api/v1/agents/alpha/subagents", false, http.StatusConflict, "subagent_reader_absent"},
		{"tailer restarting", []client.Object{subagentAgent("alpha", "claude-code"), tailerDown}, "/api/v1/agents/alpha/subagents", false, http.StatusServiceUnavailable, "subagent_reader_unavailable"},
		{"exec not configured", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents", true, http.StatusServiceUnavailable, "service_unavailable"},
		{"legacy tailer container", []client.Object{subagentAgent("alpha", "claude-code"), legacyTailer}, "/api/v1/agents/alpha/subagents", false, http.StatusOK, ""},
		{"uppercase id", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents/ABC/steps", false, http.StatusBadRequest, "invalid_subagent_id"},
		{"negative cursor", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents/ab/steps?after=-1", false, http.StatusBadRequest, "invalid_cursor"},
		{"non-numeric cursor", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents/ab/steps?after=1e3", false, http.StatusBadRequest, "invalid_cursor"},
		{"unknown subpath", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents/ab/meta", false, http.StatusNotFound, "not_found"},
		{"trailing slash", []client.Object{subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1")}, "/api/v1/agents/alpha/subagents/", false, http.StatusNotFound, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{respond: func(argv []string) string {
				if argv[4] == "list" {
					return sampleListDoc
				}
				return sampleStepsDoc
			}}
			if tc.noExec {
				exec = nil
			}
			_, h := subagentServer(t, exec, tc.objs...)
			rr := subagentGet(h, subagentTestKey, tc.path)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			if tc.wantCode != "" && !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("body %s, want code %s", rr.Body.String(), tc.wantCode)
			}
			if strings.Contains(tc.name, "not reported") {
				if strings.TrimSpace(rr.Body.String()) != `{"supported":false,"reason":"not_reported_by_runtime"}` {
					t.Fatalf("unsupported body = %s", rr.Body.String())
				}
				if exec.count() != 0 {
					t.Fatal("an unsupported runtime's pod was read")
				}
			}
			if tc.want != http.StatusOK && exec != nil && exec.count() != 0 {
				t.Fatal("the pod was read for a request that failed before it")
			}
		})
	}
}

func TestSubagentsErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stdout   string
		stderr   string
		err      error
		want     int
		wantCode string
	}{
		{"not found", `{"error":"not_found"}`, "", nil, http.StatusNotFound, "subagent_not_found"},
		{"pruned", `{"error":"pruned"}`, "", nil, http.StatusGone, "subagent_pruned"},
		{"cursor past end", `{"error":"cursor_out_of_range"}`, "", nil, http.StatusConflict, "cursor_out_of_range"},
		{"cursor not on a line", `{"error":"invalid_cursor"}`, "", nil, http.StatusBadRequest, "invalid_cursor"},
		{"reader internal", `{"error":"internal"}`, "", nil, http.StatusBadGateway, "subagent_read_failed"},
		{"unknown reader code", `{"error":"something_new"}`, "", nil, http.StatusBadGateway, "subagent_read_failed"},
		{"garbage", `Traceback: PRIVATE-PATH`, "", nil, http.StatusBadGateway, "subagent_read_failed"},
		{"unknown field", `{"records":[],"nextCursor":0,"more":false,"omitted":0,"finished":false,"secret":"x"}`, "", nil, http.StatusBadGateway, "subagent_read_failed"},
		{"cursor went backwards", `{"records":[],"nextCursor":1,"more":false,"omitted":0,"finished":false}`, "", nil, http.StatusBadGateway, "subagent_read_failed"},
		{"exec failed with stderr", "", "python3: PRIVATE-STDERR", errors.New("command terminated with exit code 1"), http.StatusBadGateway, "subagent_read_failed"},
		{"exec timed out", "", "", context.DeadlineExceeded, http.StatusGatewayTimeout, "subagent_read_timeout"},
		{"oversized output", `{"records":[` + strings.Repeat(" ", subagentStdoutMax) + `]}`, "", nil, http.StatusBadGateway, "subagent_read_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := &fakeSubagentExec{stdout: tc.stdout, stderr: tc.stderr, err: tc.err}
			_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
			rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents/ab/steps?after=2")
			if rr.Code != tc.want || !strings.Contains(rr.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("got %d %s, want %d %s", rr.Code, rr.Body.String(), tc.want, tc.wantCode)
			}
			if strings.Contains(rr.Body.String(), "PRIVATE") {
				t.Fatal("reader output or stderr reached the caller")
			}
		})
	}

	t.Run("list rows are validated", func(t *testing.T) {
		exec := &fakeSubagentExec{stdout: strings.Replace(sampleListDoc, `"state":"running"`, `"state":"exploded"`, 1)}
		_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents"); rr.Code != http.StatusBadGateway {
			t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
		}
	})
}

func TestSubagentsExecTimeoutIsEnforced(t *testing.T) {
	old := subagentExecTimeout
	subagentExecTimeout = 50 * time.Millisecond
	t.Cleanup(func() { subagentExecTimeout = old })
	exec := &fakeSubagentExec{gate: make(chan struct{})} // never opens
	_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	start := time.Now()
	rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents")
	if rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timed out after %v", elapsed)
	}
}

func TestSubagentsListCacheIsShortAndPodScoped(t *testing.T) {
	exec := &fakeSubagentExec{stdout: sampleListDoc}
	s, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
	for i := 0; i < 3; i++ {
		if rr := subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents"); rr.Code != http.StatusOK {
			t.Fatalf("status %d", rr.Code)
		}
	}
	if exec.count() != 1 {
		t.Fatalf("execs = %d, want 1 within the cache window", exec.count())
	}

	// Expire the entry: the next read goes to the pod again.
	s.subagentReads.mu.Lock()
	c := s.subagentReads.cache["alpha"]
	c.at = c.at.Add(-subagentListTTL)
	s.subagentReads.cache["alpha"] = c
	s.subagentReads.mu.Unlock()
	subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents")
	if exec.count() != 2 {
		t.Fatalf("execs = %d, want 2 after the cache window", exec.count())
	}

	// A replacement pod never sees the old pod's rows.
	pod := &corev1.Pod{}
	if err := s.K8sClient.Get(context.Background(), types.NamespacedName{Name: "agent-alpha", Namespace: "kyber-system"}, pod); err != nil {
		t.Fatal(err)
	}
	if err := s.K8sClient.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	if err := s.K8sClient.Create(context.Background(), subagentPod("alpha", "uid-2")); err != nil {
		t.Fatal(err)
	}
	subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents")
	if exec.count() != 3 {
		t.Fatalf("execs = %d, want a fresh read for the new pod", exec.count())
	}

	// Steps are never cached.
	exec.stdout = sampleStepsDoc
	subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents/ab/steps")
	subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents/ab/steps")
	if exec.count() != 5 {
		t.Fatalf("execs = %d, want every steps read to reach the pod", exec.count())
	}
}

func TestSubagentsCacheIsBounded(t *testing.T) {
	var st subagentReadState
	now := time.Now()
	for i := 0; i < subagentCacheMax+50; i++ {
		st.store(fmt.Sprintf("agent-%d", i), subagentCached{podUID: "u", at: now.Add(time.Duration(i) * time.Millisecond)})
	}
	if len(st.cache) > subagentCacheMax {
		t.Fatalf("cache holds %d entries, over %d", len(st.cache), subagentCacheMax)
	}
	if _, ok := st.cache[fmt.Sprintf("agent-%d", subagentCacheMax+49)]; !ok {
		t.Fatal("the newest entry was evicted")
	}
}

func TestSubagentsConcurrentReadsCoalesce(t *testing.T) {
	t.Run("list callers share one exec", func(t *testing.T) {
		exec := &fakeSubagentExec{stdout: sampleListDoc, gate: make(chan struct{})}
		_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		var wg sync.WaitGroup
		codes := make([]int, 8)
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i] = subagentGet(h, subagentTestKey, "/api/v1/agents/alpha/subagents").Code
			}(i)
		}
		waitFor(t, func() bool { return exec.count() == 1 })
		time.Sleep(50 * time.Millisecond) // let the others queue behind it
		close(exec.gate)
		wg.Wait()
		for i, c := range codes {
			if c != http.StatusOK {
				t.Fatalf("caller %d got %d", i, c)
			}
		}
		if exec.count() != 1 {
			t.Fatalf("execs = %d, want 1", exec.count())
		}
	})

	t.Run("steps reads run one at a time per agent", func(t *testing.T) {
		exec := &fakeSubagentExec{stdout: sampleStepsDoc, gate: make(chan struct{})}
		_, h := subagentServer(t, exec, subagentAgent("alpha", "claude-code"), subagentPod("alpha", "uid-1"))
		paths := []string{
			"/api/v1/agents/alpha/subagents/aa/steps",
			"/api/v1/agents/alpha/subagents/aa/steps",
			"/api/v1/agents/alpha/subagents/bb/steps",
			"/api/v1/agents/alpha/subagents/cc/steps?after=0",
		}
		var wg sync.WaitGroup
		codes := make([]int, len(paths))
		for i, p := range paths {
			wg.Add(1)
			go func(i int, p string) {
				defer wg.Done()
				codes[i] = subagentGet(h, subagentTestKey, p).Code
			}(i, p)
		}
		waitFor(t, func() bool { return exec.count() >= 1 })
		time.Sleep(50 * time.Millisecond)
		close(exec.gate)
		wg.Wait()
		for i, c := range codes {
			if c != http.StatusOK {
				t.Fatalf("caller %d got %d", i, c)
			}
		}
		if exec.maxSeen.Load() != 1 {
			t.Fatalf("%d steps execs ran at once for one agent", exec.maxSeen.Load())
		}
		if n := exec.count(); n < 3 || n > 4 {
			t.Fatalf("execs = %d; want the identical reads shared when they overlap", n)
		}
	})
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSubagentVisibilityIsSurfacedConsistently(t *testing.T) {
	_, h := subagentServer(t, nil, subagentAgent("alpha", "claude-code"), subagentAgent("beta", "codex"))
	rr := subagentGet(h, subagentTestKey, "/api/v1/config")
	var cfg ConfigResponse
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &cfg) != nil {
		t.Fatalf("config: %d %s", rr.Code, rr.Body.String())
	}
	seen := map[string]bool{}
	for _, d := range cfg.Runtimes {
		declared := false
		for _, f := range d.Features {
			declared = declared || f == runtimes.SubagentVisibility
		}
		seen[d.ID] = declared
	}
	if !seen["claude-code"] || seen["codex"] || seen["hermes"] {
		t.Fatalf("config features: %v", seen)
	}
	for name, want := range map[string]bool{"alpha": true, "beta": false} {
		rr := subagentGet(h, subagentTestKey, "/api/v1/agents/"+name)
		var agent struct {
			RuntimeCapabilities map[string]runtimes.Availability `json:"runtimeCapabilities"`
		}
		if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &agent) != nil {
			t.Fatalf("agent %s: %d %s", name, rr.Code, rr.Body.String())
		}
		got, ok := agent.RuntimeCapabilities[string(runtimes.SubagentVisibility)]
		if !ok || got.Supported != want {
			t.Fatalf("agent %s runtimeCapabilities[subagent-visibility] = %+v (present %v), want supported=%v", name, got, ok, want)
		}
	}
}
