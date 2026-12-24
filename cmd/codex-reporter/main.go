package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/matty-v/kyber/pkg/runtimedetect"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/matty-v/kyber/pkg/tokenreport"
)

func main() {
	home, model := os.Getenv("HOME"), os.Getenv("CODEX_MODEL")
	if home == "" {
		log.Fatal("codex-reporter: HOME is required")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	endpointConfigured := os.Getenv("KYBER_INFERENCE_BASE_URL") != ""
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	root := filepath.Join(codexHome, "sessions")

	// ---- Credential syncer (kyber#681) ----
	// Watches ~/.codex/auth.json and pushes CLI-performed refreshes back to the
	// <name>-codex-auth Secret. ChatGPT refresh tokens are single use, so
	// without this the Secret holds an already-burnt token and the agent is
	// permanently unauthenticated after the next boot — see the type doc.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	go tokenreport.RunCodexWorkReporter(ctx, filepath.Join(codexHome, "app-server-control", "app-server-control.sock"), os.Getenv("KYBER_SIDECAR_URL"))
	// Subscription limits (MAT-237): a separate short-lived stdio app-server
	// per poll, never the session's control socket above. See limits.go.
	startLimitsCollector(ctx)
	if agentUID, routeFingerprint := os.Getenv("KYBER_AGENT_UID"), os.Getenv("KYBER_USAGE_ROUTE_FINGERPRINT"); agentUID != "" && routeFingerprint != "" {
		collector := &tokenreport.CodexUsageCollector{
			SessionsRoot: root, CursorPath: "/persist/usage/codex-cursor.json", RouteFingerprint: routeFingerprint,
			ConfiguredModel: model, Sink: &tokenreport.HTTPUsageSink{SidecarURL: os.Getenv("KYBER_SIDECAR_URL"),
				AgentUID: agentUID, RouteFingerprint: routeFingerprint, Runtime: "codex"},
		}
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				if err := collector.Scan(ctx); err != nil && ctx.Err() == nil {
					log.Printf("codex-reporter: usage collection delayed: %v", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	} else {
		log.Print("codex-reporter: usage collection unavailable until Agent pod has UID and route stamp")
	}
	credSyncer := &tokenreport.CodexCredentialSyncer{
		AuthPath:              filepath.Join(codexHome, "auth.json"),
		SeedMarkerPath:        filepath.Join(codexHome, ".kyber-seeded-auth"),
		SidecarURL:            os.Getenv("KYBER_SIDECAR_URL"),
		PushInitial:           os.Getenv("KYBER_CODEX_PUSH_INITIAL") == "1",
		InitialCredentialHash: os.Getenv("KYBER_CODEX_CREDENTIAL_HASH"),
		// fsnotify is the primary trigger; this is the missed-event backstop.
		Interval: 5 * time.Minute,
	}
	go credSyncer.Run(ctx)
	log.Printf("codex-reporter: credential syncer started (watching %s)", credSyncer.AuthPath)
	var lastActivity string
	reporterStartedAt := time.Now().UTC()
	var pendingAuthAt, lastAuthAt time.Time
	var lastActivityPath string
	var lastActivityMod time.Time
	var lastTokens time.Time
	var nextCatalog time.Time
	catalogRetry := catalogRetryMin
	bootActivity := true
	for {
		// Honour the signal context installed above. signal.NotifyContext
		// replaces SIGTERM's default disposition, so without this check the
		// reporter would stop dying on SIGTERM and instead linger until the
		// pod's grace period expired and SIGKILL landed.
		select {
		case <-ctx.Done():
			log.Print("codex-reporter: shutting down")
			return
		default:
		}
		// The full-tree scan reads every rollout file end to end, so it runs
		// exactly once at boot to recover the last-known state across restarts.
		// Every later tick uses the single-newest-file path, and only when that
		// file actually changed — otherwise this loop would re-read the whole
		// session history once per second for the life of the pod.
		state, at := tokenreport.ActivityUnknown, time.Time{}
		var authRejected bool
		var activityErr error
		if bootActivity {
			state, at, activityErr = tokenreport.DetectCodexActivity(root)
		} else if path := latest(root); path != "" {
			info, statErr := os.Stat(path)
			if statErr == nil && (path != lastActivityPath || info.ModTime().After(lastActivityMod)) {
				state, at, authRejected, activityErr = tokenreport.DetectCodexActivityFileWithAuth(path)
				lastActivityPath, lastActivityMod = path, info.ModTime()
			}
		}
		bootActivity = false
		// Only a turn completed during this reporter's lifetime can condemn
		// the current pod. Persisted rollouts from an earlier pod are ignored.
		if activityErr == nil && at.After(reporterStartedAt) && at.After(pendingAuthAt) {
			if authRejected {
				pendingAuthAt = at
			} else {
				pendingAuthAt = time.Time{}
			}
		}
		if endpointConfigured && !pendingAuthAt.IsZero() && pendingAuthAt.After(lastAuthAt) && os.Getenv("KYBER_POD_UID") != "" {
			body, _ := json.Marshal(map[string]string{
				"type": "inference_auth_rejected", "podUID": os.Getenv("KYBER_POD_UID"),
				"at": pendingAuthAt.UTC().Format(time.RFC3339),
			})
			if post(client, "event", body) == nil {
				lastAuthAt = pendingAuthAt
			}
		}
		if activityErr == nil && state != tokenreport.ActivityUnknown && state != lastActivity {
			body, _ := json.Marshal(map[string]string{
				"type": "activity", "state": state, "at": at.UTC().Format(time.RFC3339),
			})
			if post(client, "event", body) == nil {
				lastActivity = state
			}
		}
		if time.Since(lastTokens) >= 30*time.Second {
			path := latest(root)
			if path != "" {
				snap, err := tokenreport.ParseCodexLatest(path, model)
				if err == nil && snap != nil {
					body, _ := json.Marshal(snap)
					_ = post(client, "token-usage", body)
				}
			}
			lastTokens = time.Now()
		}
		// An agent on a custom inference endpoint must not publish Codex's
		// built-in OpenAI catalog. app-server's model/list reads CODEX_HOME's
		// auth.json and knows nothing about the endpoint, so the picker would
		// offer gpt-5.x ids; selecting one writes it into spec.inference.model
		// (not catalog-gated, since Codex's ModelPrefix is "gpt-"), rolls the
		// pod, and every turn then fails against an endpoint that does not
		// serve that id. Reporting nothing leaves the operator typing the id
		// they configured, which is correct.
		if !endpointConfigured && !time.Now().Before(nextCatalog) {
			err := reportCatalog(client)
			if err != nil {
				log.Printf("codex-reporter: model catalog not reported, retrying in %s: %v", catalogRetry, err)
			}
			var wait time.Duration
			wait, catalogRetry = nextCatalogDelay(err, catalogRetry)
			nextCatalog = time.Now().Add(wait)
		}
		time.Sleep(time.Second)
	}
}

const (
	catalogRetryMin = 30 * time.Second
	catalogRefresh  = time.Hour
)

// nextCatalogDelay schedules the next catalog report. A failure retries soon:
// the first model/list often races app-server startup at boot, and waiting the
// full refresh interval left a new or switched agent with no catalog, or its
// previous harness's, for up to an hour. Retries back off to the refresh
// interval.
func nextCatalogDelay(err error, retry time.Duration) (wait, nextRetry time.Duration) {
	if err == nil {
		return catalogRefresh, catalogRetryMin
	}
	return retry, min(retry*2, catalogRefresh)
}

func reportCatalog(client *http.Client) error {
	models, err := discoverModels()
	if err != nil {
		return fmt.Errorf("discovery: %w", err)
	}
	// A catalog without a verified executable version remains useful for model
	// discovery, but must not advertise effort evidence for an unknown client.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	version, versionErr := exec.CommandContext(ctx, "codex", "--version").Output()
	if versionErr == nil {
		attachEffortVersion(models, strings.TrimSpace(strings.TrimPrefix(string(version), "codex-cli ")))
	} else {
		for i := range models {
			models[i].ReasoningEffort = nil
		}
	}
	protocol := 0
	if marker, err := os.ReadFile("/usr/local/share/kyber-reasoning-effort-protocol"); err == nil && string(marker) == "2\n" {
		protocol = 2
	}
	body, err := json.Marshal(map[string]any{"runtime": "codex", "models": models, "podUID": os.Getenv("KYBER_POD_UID"), "nativeEffortProtocol": protocol})
	if err != nil {
		return err
	}
	if err := post(client, "runtime-catalog", body); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	return nil
}

type catalogModel struct {
	ID                 string                                 `json:"id"`
	DisplayName        string                                 `json:"displayName"`
	ContextWindow      int64                                  `json:"contextWindow"`
	ContextWindowKnown bool                                   `json:"contextWindowKnown"`
	ReasoningEffort    *runtimedetect.ReasoningEffortEvidence `json:"reasoningEffort,omitempty"`
}

type appServerModel struct {
	ID                        string `json:"id"`
	Model                     string `json:"model"`
	DisplayName               string `json:"displayName"`
	Hidden                    bool   `json:"hidden"`
	SupportedReasoningEfforts *[]struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

func catalogModels(items []appServerModel) []catalogModel {
	models := make([]catalogModel, 0, len(items))
	for _, item := range items {
		id := item.Model
		if id == "" {
			id = item.ID
		}
		if id == "" || item.Hidden {
			continue
		}
		// app-server's model/list schema does not publish context-window
		// metadata. Keep it explicitly unknown; the rollout token_count event
		// is the authoritative source for the model actually in use.
		model := catalogModel{ID: id, DisplayName: item.DisplayName}
		if item.SupportedReasoningEfforts != nil {
			levels := make([]string, 0, len(*item.SupportedReasoningEfforts))
			for _, option := range *item.SupportedReasoningEfforts {
				levels = append(levels, option.ReasoningEffort)
			}
			if runtimedetect.ValidateEffortLevels(levels) == nil {
				model.ReasoningEffort = &runtimedetect.ReasoningEffortEvidence{Source: "codex-model-list", Levels: levels}
			}
		}
		models = append(models, model)
	}
	return models
}

// discoverModels uses the supported Codex app-server protocol rather than a
// hard-coded OpenAI list. app-server reads the same CODEX_HOME auth.json as the
// interactive harness, so model/list is subscription-aware.
func discoverModels() ([]catalogModel, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--listen", "stdio://")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("opening app-server stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("opening app-server stdout: %w", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting app-server: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Kill()
		select {
		case <-waitCh:
		case <-time.After(time.Second):
		}
	}()
	enc := json.NewEncoder(stdin)
	if err := enc.Encode(map[string]any{"method": "initialize", "id": 1, "params": map[string]any{"clientInfo": map[string]string{"name": "kyber", "title": "Kyber", "version": "1"}}}); err != nil {
		return nil, fmt.Errorf("writing app-server initialize: %w", err)
	}
	type response struct {
		ID     int `json:"id"`
		Result struct {
			Data []appServerModel `json:"data"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 2<<20)
	initialized := false
	for scanner.Scan() {
		var resp response
		if json.Unmarshal(scanner.Bytes(), &resp) != nil {
			continue
		}
		if resp.ID == 1 && !initialized {
			if len(resp.Error) > 0 && string(resp.Error) != "null" {
				return nil, fmt.Errorf("app-server initialize returned %s", resp.Error)
			}
			if err := enc.Encode(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
				return nil, fmt.Errorf("writing app-server initialized: %w", err)
			}
			if err := enc.Encode(map[string]any{"method": "model/list", "id": 2, "params": map[string]any{"limit": 100, "includeHidden": false}}); err != nil {
				return nil, fmt.Errorf("writing app-server model/list: %w", err)
			}
			initialized = true
			continue
		}
		if resp.ID != 2 {
			continue
		}
		if len(resp.Error) > 0 && string(resp.Error) != "null" {
			return nil, fmt.Errorf("app-server model/list returned %s", resp.Error)
		}
		return catalogModels(resp.Result.Data), nil
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading app-server response: %w", err)
	}
	return nil, fmt.Errorf("app-server closed before model/list response")
}

func post(client *http.Client, endpoint string, body []byte) error {
	resp, err := client.Post("http://127.0.0.1:8091/"+endpoint, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s returned %s", endpoint, resp.Status)
	}
	return nil
}

func latest(root string) string {
	var best string
	var bestTime time.Time
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		info, err := d.Info()
		if err == nil && (best == "" || info.ModTime().After(bestTime)) {
			best, bestTime = path, info.ModTime()
		}
		return nil
	})
	return best
}

// attachEffortVersion accepts only bounded executable versions. No installed
// default or current web documentation can stand in for the actual client.
func attachEffortVersion(models []catalogModel, version string) {
	for i := range models {
		if models[i].ReasoningEffort == nil {
			continue
		}
		models[i].ReasoningEffort.HarnessVersion = version
		if models[i].ReasoningEffort.Validate("codex") != nil {
			models[i].ReasoningEffort = nil
		}
	}
}
