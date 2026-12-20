package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
	"github.com/matty-v/kyber/pkg/subscriptionlimits/collector"
)

// Subscription-limits collector for the Codex runtime (MAT-237).
//
// Every few minutes it starts a short-lived `codex app-server --listen
// stdio://` (the same supported protocol and process shape discoverModels
// uses for the model catalog), asks account/read and account/rateLimits/read,
// maps the answer to the runtime-neutral pkg/subscriptionlimits report and
// hands it to the shared collector, which asks the sidecar for consent first,
// posts, backs off and logs once per state.
//
// It never connects to the running session's app-server-control.sock and
// never starts or reads a thread, so the agent's conversation, its rollout
// files and the native work inventory are untouched.

const (
	// limitsExchangeTimeout bounds one whole app-server exchange: process
	// start, handshake and both calls.
	limitsExchangeTimeout = 45 * time.Second

	// maxAppServerLine bounds one JSON line read from the app-server;
	// maxSkippedLines bounds the notifications skipped while waiting for one
	// answer.
	maxAppServerLine = 2 << 20
	maxSkippedLines  = 256

	sessionWindowMinutes = 300
	weeklyWindowMinutes  = 10080

	// defaultLimitID is the limit id of Codex's default bucket, which
	// rateLimits repeats.
	defaultLimitID = "codex"

	chatGPTAccountType = "chatgpt"
)

// subscriptionSignIn reports whether this pod can be on a ChatGPT sign-in at
// all, from the same environment start-codex.sh branches on: an agent with a
// spec.inference override gets KYBER_INFERENCE_BASE_URL, and both that agent
// and an API-key agent get OPENAI_API_KEY. Either means there is no
// subscription to report on, and it cannot change without a pod roll, so the
// collector is not started. account/read's account type is checked on every
// cycle as well; the environment is checked first because an auth.json left
// on the persistent volume by an earlier ChatGPT sign-in would still answer
// "chatgpt" for an agent that has since moved to its own endpoint.
func subscriptionSignIn(getenv func(string) string) (ok bool, reason string) {
	if getenv("KYBER_INFERENCE_BASE_URL") != "" {
		return false, "a custom inference endpoint"
	}
	if getenv("OPENAI_API_KEY") != "" {
		return false, "an API key"
	}
	return true, ""
}

// startLimitsCollector runs the collector until ctx ends. The goroutine
// always starts for a ChatGPT sign-in, also when KYBER_SUBSCRIPTION_USAGE is
// off: the per-cycle consent check is what lets an opt-in resume with no
// restart.
func startLimitsCollector(ctx context.Context) {
	logf := func(format string, args ...any) {
		log.Printf("codex-reporter: subscription limits: "+format, args...)
	}
	if ok, reason := subscriptionSignIn(os.Getenv); !ok {
		logf("not collected: this agent uses %s, not a ChatGPT sign-in", reason)
		return
	}
	cfg := collector.ConfigFromEnv(os.Getenv, logf)
	reader := &limitsReader{start: startAppServer("codex")}
	logf("collector started (interval=%s, first run in %s)", cfg.Interval, cfg.InitialDelay)
	go collector.New(cfg, reader.read, logf).Run(ctx, cfg.InitialDelay)
}

// rpcError is a JSON-RPC error answer. raw is kept only to classify it; it is
// never logged.
type rpcError struct {
	Code int `json:"code"`
	raw  json.RawMessage
}

// appServerSession is one initialized app-server conversation. It is the seam
// tests use so they never start the real CLI.
type appServerSession interface {
	// call sends one request and returns its result, or the JSON-RPC error
	// the server answered, or a transport error. Error text never contains
	// anything the server sent.
	call(method string, params any) (json.RawMessage, *rpcError, error)
	// close ends the conversation and kills the process.
	close()
}

// appServerStarter starts an app-server and completes the handshake.
type appServerStarter func(ctx context.Context) (appServerSession, error)

// startAppServer runs the real CLI: `<bin> app-server --listen stdio://` in
// its own process group, stderr discarded, killed with its children when ctx
// ends or the session is closed.
func startAppServer(bin string) appServerStarter {
	return func(ctx context.Context) (appServerSession, error) {
		ctx, cancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(ctx, bin, "app-server", "--listen", "stdio://")
		cmd.Stderr = io.Discard
		// The npm package's `codex` is a launcher that spawns the native
		// binary, so the whole group is killed, not just the launcher.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = 5 * time.Second
		stdin, err := cmd.StdinPipe()
		if err != nil {
			cancel()
			return nil, fmt.Errorf("opening app-server stdin: %w", err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			cancel()
			return nil, fmt.Errorf("opening app-server stdout: %w", err)
		}
		if err := cmd.Start(); err != nil {
			cancel()
			return nil, fmt.Errorf("starting app-server: %w", err)
		}
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), maxAppServerLine)
		s := &stdioSession{ctx: ctx, cancel: cancel, cmd: cmd, stdin: stdin, enc: json.NewEncoder(stdin), scanner: scanner}
		_, rpcErr, err := s.call("initialize", map[string]any{"clientInfo": map[string]string{"name": "kyber", "title": "Kyber", "version": "1"}})
		if err == nil && rpcErr != nil {
			err = fmt.Errorf("app-server refused initialize (code %d)", rpcErr.Code)
		}
		if err == nil {
			err = s.send(map[string]any{"method": "initialized", "params": map[string]any{}})
		}
		if err != nil {
			s.close()
			return nil, err
		}
		return s, nil
	}
}

type stdioSession struct {
	ctx     context.Context
	cancel  context.CancelFunc
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	enc     *json.Encoder
	scanner *bufio.Scanner
	id      int64
}

func (s *stdioSession) send(message map[string]any) error {
	if err := s.enc.Encode(message); err != nil {
		if s.ctx.Err() != nil {
			return errors.New("the app-server exchange timed out")
		}
		return errors.New("writing to the app-server failed")
	}
	return nil
}

func (s *stdioSession) call(method string, params any) (json.RawMessage, *rpcError, error) {
	s.id++
	message := map[string]any{"method": method, "id": s.id}
	if params != nil {
		message["params"] = params
	}
	if err := s.send(message); err != nil {
		return nil, nil, err
	}
	for skipped := 0; skipped <= maxSkippedLines; skipped++ {
		if !s.scanner.Scan() {
			if s.ctx.Err() != nil {
				return nil, nil, errors.New("the app-server exchange timed out")
			}
			return nil, nil, fmt.Errorf("the app-server closed before answering %s", method)
		}
		var answer struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		// Notifications carry no id; a request from the server carries a
		// method. Neither is the answer.
		if json.Unmarshal(s.scanner.Bytes(), &answer) != nil || answer.ID == nil || *answer.ID != s.id || answer.Method != "" {
			continue
		}
		if len(answer.Error) > 0 && string(answer.Error) != "null" {
			failure := &rpcError{raw: bytes.Clone(answer.Error)}
			_ = json.Unmarshal(answer.Error, failure)
			return nil, failure, nil
		}
		return bytes.Clone(answer.Result), nil, nil
	}
	return nil, nil, fmt.Errorf("the app-server sent no answer to %s", method)
}

func (s *stdioSession) close() {
	_ = s.stdin.Close()
	s.cancel()
	_ = s.cmd.Wait()
}

// rawAccount is the part of account/read's result the collector reads.
type rawAccount struct {
	Account *struct {
		Type     string `json:"type"`
		Email    string `json:"email"`
		PlanType string `json:"planType"`
	} `json:"account"`
}

// rawRateLimits is the part of account/rateLimits/read's result the collector
// reads. Credits, reset credits and the account and user ids in the same
// answer are deliberately not decoded: they are never forwarded.
type rawRateLimits struct {
	RateLimits *rawSnapshot               `json:"rateLimits"`
	ByLimitID  map[string]json.RawMessage `json:"rateLimitsByLimitId"`
}

type rawSnapshot struct {
	LimitID   string          `json:"limitId"`
	LimitName string          `json:"limitName"`
	PlanType  string          `json:"planType"`
	Primary   json.RawMessage `json:"primary"`
	Secondary json.RawMessage `json:"secondary"`
}

// rawWindow is one rate-limit window. The schema says integers; numbers are
// decoded leniently so a fractional percentage is not a parse failure.
type rawWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *float64 `json:"windowDurationMins"`
	ResetsAt           *float64 `json:"resetsAt"`
}

// limitsReader reads the account and its limits over one app-server exchange.
type limitsReader struct {
	start appServerStarter
}

// read is the collector's ReadFunc. It returns a nil report plus a state and
// message when there is nothing to post. Messages never contain the account
// email or anything the app-server answered.
func (r *limitsReader) read(ctx context.Context) (*subscriptionlimits.Report, string, string) {
	ctx, cancel := context.WithTimeout(ctx, limitsExchangeTimeout)
	defer cancel()
	session, err := r.start(ctx)
	if err != nil {
		return nil, "app-server-failed", fmt.Sprintf("starting the Codex app-server failed: %v", err)
	}
	defer session.close()

	accountResult, rpcErr, err := session.call("account/read", map[string]any{"refreshToken": false})
	if err != nil {
		return nil, "account-failed", fmt.Sprintf("reading the Codex account failed: %v", err)
	}
	if rpcErr != nil {
		return nil, fmt.Sprintf("account-refused-%d", rpcErr.Code), fmt.Sprintf("Codex refused the account call (code %d)", rpcErr.Code)
	}
	var account rawAccount
	if json.Unmarshal(accountResult, &account) != nil {
		return nil, "account-unreadable", "the Codex account answer was not readable"
	}
	// account/read is the authority on the sign-in: an API-key login answers
	// type "apiKey" and a signed-out CLI answers a null account. Neither has
	// subscription limits, and the rate-limits call is not made for them.
	if account.Account == nil || account.Account.Type != chatGPTAccountType {
		return nil, "not-subscription", "not signed in to Codex with a ChatGPT subscription; no subscription limits to report"
	}
	email := strings.TrimSpace(account.Account.Email)
	if email == "" {
		return nil, "no-email", "the Codex account names no email; no subscription limits to report"
	}

	limitsResult, rpcErr, err := session.call("account/rateLimits/read", nil)
	if err != nil {
		return nil, "limits-failed", fmt.Sprintf("reading the Codex rate limits failed: %v", err)
	}
	if rpcErr != nil {
		if usageUnavailable(rpcErr.raw) {
			return nil, "usage-unavailable", "Codex reports usage as unavailable for this account; nothing to report"
		}
		return nil, fmt.Sprintf("limits-refused-%d", rpcErr.Code), fmt.Sprintf("Codex refused the rate-limits call (code %d); nothing to report", rpcErr.Code)
	}
	var rateLimits rawRateLimits
	if json.Unmarshal(limitsResult, &rateLimits) != nil {
		return nil, "limits-unreadable", "the Codex rate-limits answer was not readable"
	}
	limits, snapshotPlan := mapRateLimits(rateLimits)
	if len(limits) == 0 {
		if usageUnavailable(limitsResult) {
			return nil, "usage-unavailable", "Codex reports usage as unavailable for this account; nothing to report"
		}
		return nil, "no-limits", "Codex returned no rate-limit windows; nothing to report"
	}

	plan := strings.TrimSpace(account.Account.PlanType)
	if plan == "" {
		plan = snapshotPlan
	}
	return &subscriptionlimits.Report{
		Provider: subscriptionlimits.ProviderOpenAI,
		Account: subscriptionlimits.Account{
			Email: email,
			Plan:  collector.Truncate(collector.DisplayPlan(plan), subscriptionlimits.MaxPlanLength),
		},
		Limits: limits,
	}, "", ""
}

// usageUnavailable recognises Codex's "usageUnavailable" marker wherever it
// appears in an answer that carries no usable limits. It is "no reading", not
// a failure.
func usageUnavailable(raw json.RawMessage) bool {
	return bytes.Contains(raw, []byte("usageUnavailable"))
}

// mapRateLimits converts the answer to wire limits: the default bucket's
// windows first, unscoped, then every other limit id's windows scoped by its
// name, in limit-id order. It also returns the default bucket's plan type.
//
// rateLimitsByLimitId repeats the default bucket under its own id; that entry
// is used only when rateLimits itself is missing, so the default bucket is
// never emitted twice.
func mapRateLimits(in rawRateLimits) ([]subscriptionlimits.Limit, string) {
	defaultID := defaultLimitID
	if in.RateLimits != nil && strings.TrimSpace(in.RateLimits.LimitID) != "" {
		defaultID = strings.TrimSpace(in.RateLimits.LimitID)
	}
	defaults := in.RateLimits
	if defaults == nil {
		defaults = decodeSnapshot(in.ByLimitID[defaultID])
	}
	var limits []subscriptionlimits.Limit
	plan := ""
	if defaults != nil {
		plan = strings.TrimSpace(defaults.PlanType)
		limits = appendWindows(limits, "", defaults)
	}

	keys := make([]string, 0, len(in.ByLimitID))
	for key := range in.ByLimitID {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		snapshot := decodeSnapshot(in.ByLimitID[key])
		if snapshot == nil {
			continue
		}
		id := strings.TrimSpace(snapshot.LimitID)
		if id == "" {
			id = strings.TrimSpace(key)
		}
		if id == defaultID || key == defaultID {
			continue
		}
		name := strings.TrimSpace(snapshot.LimitName)
		if name == "" {
			name = id
		}
		limits = appendWindows(limits, name, snapshot)
	}
	return limits, plan
}

func decodeSnapshot(raw json.RawMessage) *rawSnapshot {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var snapshot rawSnapshot
	if json.Unmarshal(raw, &snapshot) != nil {
		return nil
	}
	return &snapshot
}

// appendWindows maps a bucket's primary and secondary windows. Which slot a
// window sits in says nothing about what it is (a weekly-only plan reports
// its weekly window as primary), so each is classified by its duration.
func appendWindows(limits []subscriptionlimits.Limit, name string, snapshot *rawSnapshot) []subscriptionlimits.Limit {
	for _, raw := range []json.RawMessage{snapshot.Primary, snapshot.Secondary} {
		if len(limits) >= subscriptionlimits.MaxLimits {
			break
		}
		if limit, ok := mapWindow(name, raw); ok {
			limits = append(limits, limit)
		}
	}
	return limits
}

// mapWindow maps one window. name is "" for the default bucket, else the
// limit's name. A window without a percentage is left out: an absent limit is
// never sent as zero.
func mapWindow(name string, raw json.RawMessage) (subscriptionlimits.Limit, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return subscriptionlimits.Limit{}, false
	}
	var window rawWindow
	if json.Unmarshal(raw, &window) != nil || window.UsedPercent == nil {
		return subscriptionlimits.Limit{}, false
	}
	minutes := 0
	if d := window.WindowDurationMins; d != nil && *d >= 1 && *d <= subscriptionlimits.MaxWindowMinutes {
		minutes = int(math.Round(*d))
	}
	limit := subscriptionlimits.Limit{PercentUsed: *window.UsedPercent, WindowMinutes: minutes, Scope: name}
	switch minutes {
	case sessionWindowMinutes:
		limit.Kind = subscriptionlimits.KindSession
	case weeklyWindowMinutes:
		limit.Kind = subscriptionlimits.KindWeekly
	default:
		limit.Kind = subscriptionlimits.KindOther
		description := "unknown window"
		if minutes > 0 {
			description = fmt.Sprintf("%d min", minutes)
		}
		limit.Scope = description
		if name != "" {
			limit.Scope = name + ": " + description
		}
	}
	limit.Scope = collector.Truncate(limit.Scope, subscriptionlimits.MaxScopeLength)
	// Unix seconds; bounded so a nonsense value cannot overflow the year.
	if at := window.ResetsAt; at != nil && *at >= 1 && *at < 1e11 {
		resetsAt := time.Unix(int64(*at), 0).UTC()
		limit.ResetsAt = &resetsAt
	}
	return limit, true
}
