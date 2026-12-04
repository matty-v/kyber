package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/matty-v/kyber/pkg/api"
	"github.com/matty-v/kyber/pkg/briefstore"
	"github.com/matty-v/kyber/pkg/podtoken"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func TestAPIReadinessRequiresListener(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	check, err := listenerReady(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	if err := check(request); err != nil {
		t.Fatalf("bound listener reported unready: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := check(request); err == nil {
		t.Fatal("readiness accepted a missing listener")
	}
}

func TestHTTPAPIsServeBeforeAndAfterLeaderFailover(t *testing.T) {
	if assets := os.Getenv("KUBEBUILDER_ASSETS"); assets == "" {
		if _, err := os.Stat(filepath.Join("/usr/local/kubebuilder/bin", "kube-apiserver")); os.IsNotExist(err) {
			t.Skip("envtest assets unavailable")
		}
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})

	const installationKey = "test-installation-key"
	signingKey := []byte("test-internal-signing-key-with-32-bytes")
	agentToken := podtoken.Sign("test-agent", signingKey)
	store := briefstore.NewMemoryStore()
	if err := store.Put(t.Context(), "test-agent", &briefstore.Brief{Version: 1, AgentName: "test-agent"}); err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Timeout: time.Second}
	t.Cleanup(httpClient.CloseIdleConnections)
	type replica struct {
		public, internal, probes, uid string
		leaderWork                    chan struct{}
		stop                          func()
	}
	startReplica := func(uid string) replica {
		t.Helper()
		r := replica{public: freeHTTPAddr(t), internal: freeHTTPAddr(t), probes: freeHTTPAddr(t), uid: uid, leaderWork: make(chan struct{})}
		lease, renew, retry := 8*time.Second, 5*time.Second, 500*time.Millisecond
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Metrics:                       metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress:        r.probes,
			LeaderElection:                true,
			LeaderElectionNamespace:       "default",
			LeaderElectionID:              "kyber-api-ha-test",
			LeaderElectionReleaseOnCancel: true,
			LeaseDuration:                 &lease,
			RenewDeadline:                 &renew,
			RetryPeriod:                   &retry,
		})
		if err != nil {
			t.Fatal(err)
		}
		public := &api.Server{Addr: r.public, APIKey: installationKey, OperatorCredentialPodUID: r.uid}
		internal := api.NewInternalServer(store, api.WithInternalAuth(api.NewHMACInternalAuthenticator(signingKey), false))
		if err := registerHTTPAPIs(mgr, public, internal, r.internal); err != nil {
			t.Fatal(err)
		}
		if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
			close(r.leaderWork)
			<-ctx.Done()
			return nil
		})); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := mgr.Start(ctx); err != nil {
				t.Error(err)
			}
		}()
		r.stop = func() {
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Error("manager did not stop")
			}
		}
		t.Cleanup(r.stop)
		err = wait.PollUntilContextTimeout(t.Context(), 50*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+r.probes+"/readyz", nil)
			if err != nil {
				return false, err
			}
			resp, err := httpClient.Do(req)
			if err != nil {
				return false, nil
			}
			resp.Body.Close()
			return resp.StatusCode == http.StatusOK, nil
		})
		if err != nil {
			t.Fatalf("replica %s did not become ready: %v", uid, err)
		}
		return r
	}
	awaitLeaderWork := func(r replica) {
		t.Helper()
		select {
		case <-r.leaderWork:
		case <-time.After(10 * time.Second):
			t.Fatalf("replica %s did not start leader work", r.uid)
		}
	}
	request := func(method, addr, path, bearer string, cookie *http.Cookie, want int) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+addr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s at %s returned %d, want %d: %s (%v)", method, path, addr, resp.StatusCode, want, body, err)
		}
		return resp, body
	}
	checkAPIs := func(r replica, cookie *http.Cookie) {
		t.Helper()
		request(http.MethodGet, r.public, "/api/v1/version", "", cookie, http.StatusOK)
		_, body := request(http.MethodGet, r.public, "/api/v1/operator-credentials/current", installationKey, nil, http.StatusOK)
		var credential struct {
			ControlPlanePodUID string `json:"controlPlanePodUid"`
			Authority          string `json:"authority"`
		}
		if err := json.Unmarshal(body, &credential); err != nil || credential.ControlPlanePodUID != r.uid || credential.Authority != "configuration" {
			t.Fatalf("unexpected current credential at %s: %s (%v)", r.public, body, err)
		}
		request(http.MethodGet, r.internal, "/internal/agents/test-agent/session-brief", "", nil, http.StatusUnauthorized)
		request(http.MethodGet, r.internal, "/internal/agents/test-agent/session-brief", agentToken, nil, http.StatusOK)
	}

	leader := startReplica("11111111-1111-4111-8111-111111111111")
	awaitLeaderWork(leader)
	standby := startReplica("22222222-2222-4222-8222-222222222222")
	select {
	case <-standby.leaderWork:
		t.Fatal("standby started leader-only work")
	default:
	}
	resp, _ := request(http.MethodPost, leader.public, "/api/v1/browser-session", installationKey, nil, http.StatusNoContent)
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one browser session cookie, got %d", len(cookies))
	}
	checkAPIs(leader, cookies[0])
	checkAPIs(standby, cookies[0])

	leader.stop()
	checkAPIs(standby, cookies[0])
	awaitLeaderWork(standby)
	checkAPIs(standby, cookies[0])
}

func freeHTTPAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return listener.Addr().String()
}
