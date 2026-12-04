package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	internalapi "github.com/matty-v/kyber/pkg/api"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// replicaRunnable starts after the manager cache syncs, independently of the
// leadership lease. Use it for request serving and per-replica housekeeping.
type replicaRunnable func(context.Context) error

func (r replicaRunnable) Start(ctx context.Context) error { return r(ctx) }
func (replicaRunnable) NeedLeaderElection() bool          { return false }

func registerHTTPAPIs(mgr manager.Manager, public *internalapi.Server, internal *internalapi.InternalServer, internalAddr string) error {
	if err := mgr.Add(replicaRunnable(public.Start)); err != nil {
		return fmt.Errorf("registering public API: %w", err)
	}
	if err := mgr.Add(replicaRunnable(func(ctx context.Context) error {
		return internal.Start(ctx, internalAddr)
	})); err != nil {
		return fmt.Errorf("registering internal API: %w", err)
	}
	for name, addr := range map[string]string{"public-api": public.Addr, "internal-api": internalAddr} {
		check, err := listenerReady(addr)
		if err != nil {
			return fmt.Errorf("configuring readiness for %s: %w", name, err)
		}
		if err := mgr.AddReadyzCheck(name, check); err != nil {
			return fmt.Errorf("registering readiness for %s: %w", name, err)
		}
	}
	return nil
}

func listenerReady(addr string) (healthz.Checker, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host == "" {
		host = "localhost"
	}
	addr = net.JoinHostPort(host, port)
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	return func(req *http.Request) error {
		conn, err := dialer.DialContext(req.Context(), "tcp", addr)
		if err != nil {
			return err
		}
		_ = conn.Close()
		return nil
	}, nil
}
