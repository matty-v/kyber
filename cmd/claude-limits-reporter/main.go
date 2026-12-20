// Package main is the entrypoint for the Kyber subscription-limits poller for
// the Claude Code runtime (MAT-237).
//
// Runs inside every claude-code agent pod, outside the agent's tmux session.
// Every few minutes it asks the Claude Code CLI for its usage report (the
// documented non-interactive `/usage` call, which makes no model request),
// reads the account from `claude auth status`, maps both to the runtime-neutral
// pkg/subscriptionlimits report and POSTs it to the in-pod status sidecar's
// /subscription-limits path. The sidecar adds the pod token; this binary knows
// no control-plane URL or credential.
//
// Optional env:
//
//	KYBER_SUBSCRIPTION_USAGE                 — "off" disables the poller (the
//	                                           operator opted the agent out);
//	                                           unset or anything else is on
//	KYBER_SUBSCRIPTION_LIMITS_INTERVAL       — default "5m" (Go duration, min 1m)
//	KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY  — default "45s" (Go duration)
//	KYBER_SUBSCRIPTION_LIMITS_WORKDIR        — neutral working directory for the
//	                                           CLI, default /tmp/kyber-subscription-limits
//	KYBER_SIDECAR_URL                        — default "http://127.0.0.1:8091"
//
// The poller never exits on a failed cycle; it logs a state change once and
// tries again. SIGTERM shuts it down.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const (
	defaultInterval     = 5 * time.Minute
	minInterval         = time.Minute
	defaultInitialDelay = 45 * time.Second
	defaultSidecarURL   = "http://127.0.0.1:8091"
	defaultWorkDir      = "/tmp/kyber-subscription-limits"
)

func main() {
	log.SetPrefix("claude-limits-reporter: ")
	if !collectionEnabled(os.Getenv("KYBER_SUBSCRIPTION_USAGE")) {
		log.Print("subscription usage collection is off for this agent; not polling")
		return
	}

	interval := durationEnv("KYBER_SUBSCRIPTION_LIMITS_INTERVAL", defaultInterval)
	if interval < minInterval {
		interval = minInterval
	}
	initialDelay := durationEnv("KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY", defaultInitialDelay)
	if initialDelay < 0 {
		initialDelay = 0
	}
	workDir := os.Getenv("KYBER_SUBSCRIPTION_LIMITS_WORKDIR")
	if workDir == "" {
		workDir = defaultWorkDir
	}
	// The working directory must not be the agent's workspace: Claude Code
	// keys project state on it. A private empty directory keeps the call
	// away from the agent's project settings, memory and session list.
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		log.Fatalf("creating working directory: %v", err)
	}
	sidecarURL := strings.TrimRight(os.Getenv("KYBER_SIDECAR_URL"), "/")
	if sidecarURL == "" {
		sidecarURL = defaultSidecarURL
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()

	p := &poller{
		run:        execRunner("claude"),
		workDir:    workDir,
		sidecarURL: sidecarURL,
		client:     &http.Client{Timeout: 10 * time.Second},
		interval:   interval,
		logf:       log.Printf,
	}
	log.Printf("started (interval=%s, first run in %s)", interval, initialDelay)
	if !sleep(ctx, initialDelay) {
		return
	}
	for {
		if !sleep(ctx, p.cycle(ctx)) {
			return
		}
	}
}

// collectionEnabled applies the cross-part consent contract: the controller
// passes KYBER_SUBSCRIPTION_USAGE=on|off; only an explicit "off" disables the
// poller, so an older control plane that sets nothing leaves it on.
func collectionEnabled(value string) bool {
	return !strings.EqualFold(strings.TrimSpace(value), "off")
}

func durationEnv(name string, fallback time.Duration) time.Duration {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		log.Printf("ignoring invalid %s; using %s", name, fallback)
		return fallback
	}
	return d
}

// sleep waits for d or until ctx ends; it reports whether to keep going.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
