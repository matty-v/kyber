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
//	KYBER_SUBSCRIPTION_USAGE                 — boot-time fallback only: "off"
//	                                           skips a cycle whose consent
//	                                           check got no usable answer;
//	                                           unset or anything else runs it
//	KYBER_SUBSCRIPTION_LIMITS_INTERVAL       — default "5m" (Go duration, min 1m)
//	KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY  — default "45s" (Go duration)
//	KYBER_SUBSCRIPTION_LIMITS_WORKDIR        — neutral working directory for the
//	                                           CLI, default /tmp/kyber-subscription-limits
//	KYBER_SIDECAR_URL                        — default "http://127.0.0.1:8091"
//
// Before each cycle the poller asks the sidecar (GET /subscription-limits)
// whether the operator allows collection for this agent, so opting out or back
// in takes effect within one interval with no pod restart. The process always
// starts and keeps running, also while collection is off.
//
// The consent check, the POST, the 502 back-off and the log-once behaviour
// are pkg/subscriptionlimits/collector, shared with the Codex collector; this
// binary supplies only the Claude Code read.
//
// The poller never exits on a failed cycle; it logs a state change once and
// tries again. SIGTERM shuts it down.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/matty-v/kyber/pkg/subscriptionlimits/collector"
)

const defaultWorkDir = "/tmp/kyber-subscription-limits"

func main() {
	log.SetPrefix("claude-limits-reporter: ")
	cfg := collector.ConfigFromEnv(os.Getenv, log.Printf)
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
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()

	p := newPoller(cfg, execRunner("claude"), workDir, log.Printf)
	log.Printf("started (interval=%s, first run in %s)", cfg.Interval, cfg.InitialDelay)
	p.Run(ctx, cfg.InitialDelay)
}
