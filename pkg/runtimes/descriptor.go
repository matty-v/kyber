package runtimes

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
)

const ContractVersion = "1.0"
const InteractiveProfile = "interactive-tmux-v1"

// RuntimeProbeFailureExitCode is reserved by the shared harness bootstrap for
// an unusable runtime executable. Runtime-owned failure categories must not
// reuse it because probe classification intentionally runs first.
const RuntimeProbeFailureExitCode int32 = 43

type Feature string

const (
	SessionRestart       Feature = "session-restart"
	SessionResume        Feature = "session-resume"
	Compaction           Feature = "compaction"
	JobTurnHooks         Feature = "job-turn-hooks"
	TaskReceipts         Feature = "task-receipts"
	TaskTools            Feature = "task-tools"
	ModelCatalog         Feature = "model-catalog"
	ReasoningEffort      Feature = "reasoning-effort"
	UsageReporting       Feature = "usage-reporting"
	RuntimeRepairFeature Feature = "runtime-repair"
	// CustomInferenceEndpoint declares that the runtime honours
	// Agent.spec.inference — an operator-supplied model endpoint Kyber does
	// not host. A runtime that does not declare it ignores the field, so the
	// API refuses to write it there rather than accepting a setting that
	// would silently do nothing.
	CustomInferenceEndpoint Feature = "custom-inference-endpoint"
	// SubagentVisibility declares that Kyber can read the runtime's native
	// subagents live from the agent's disk: the rows and the per-subagent
	// steps behind GET /api/v1/agents/{name}/subagents (MAT-231). A runtime
	// that does not declare it is answered with supported=false, which the
	// console shows as "Subagents aren't reported by this runtime". Declare
	// it only after qualifying that runtime's on-disk subagent format.
	SubagentVisibility Feature = "subagent-visibility"
	// SubscriptionLimits declares that the runtime can report how full the
	// agent's flat-rate provider subscription is (session, weekly and any
	// other limits, with reset times) through a supported provider interface
	// (MAT-237). It is separate from UsageReporting, which means token
	// events. The control plane refuses a subscription-limits report from an
	// agent whose runtime does not declare it. Declared support is not a
	// promise that a reading exists: API-key and custom-endpoint agents have
	// no subscription, and an agent with no reading is simply absent from
	// GET /api/v1/usage/limits, never shown as zero.
	SubscriptionLimits Feature = "subscription-limits"
	// AutoPermissionMode declares that the runtime honours
	// Agent.spec.permissionMode "auto": its harness has a mode in which a
	// reviewer checks risky actions, and the start script can run it with
	// nobody at the terminal (MAT-263). A runtime that does not declare it
	// ignores the field, so the API refuses to write it there rather than
	// letting an operator believe an unreviewed agent is reviewed.
	AutoPermissionMode Feature = "auto-permission-mode"
	// SessionInput declares that Kyber can type into the runtime's live
	// session on an operator's word: send it a message
	// (POST /api/v1/agents/{name}/message) and interrupt the turn it is
	// working on (POST /api/v1/agents/{name}/interrupt), through the in-pod
	// script kyber-session-input. Declare it only after proving on a real
	// agent of that runtime how a pasted message is taken idle and mid-turn,
	// what its screen shows while a turn runs, and what a single Escape does
	// then: the script sends Escape only when the runtime's own status area
	// says a turn is running. A runtime that does not declare it is refused
	// with 422, and the console shows neither the message box nor the
	// interrupt action.
	SessionInput Feature = "session-input"
	// SessionKeys declares that Kyber can press ONE named key in the
	// runtime's live session on an operator's word
	// (POST /api/v1/agents/{name}/key), through `kyber-session-input key`:
	// the safety net for a wait Kyber cannot read (a permission prompt, any
	// dialog no reader recognises). The key comes from a fixed list and is
	// never text. The script reads no screen for it, so it needs no proof of
	// what a screen looks like; it does need the harness to run alone in the
	// `agent` tmux pane, which is what the script checks. Declared by the
	// runtimes that ship the script and declare SessionInput. A runtime that
	// does not declare it is refused with 422, and the console shows no
	// terminal keys.
	SessionKeys Feature = "session-keys"
	// ScreenPrompt declares that Kyber can read, off the runtime's own
	// screen, a choice the harness drew itself (a prompt that is in no file
	// and that the pending-question reader cannot see, such as Claude Code's
	// "Trust this folder?") and confirm one of its options, through the
	// in-pod script kyber-screen-prompt. GET …/pending-question then reports
	// it as kind "prompt" to callers who also hold agents:exec, and
	// POST …/pending-question/answer answers it. Declare it only after
	// capturing that runtime's prompt on a real agent and proving its keys
	// there: the script recognises one exact screen shape per runtime and
	// calls everything else "nothing pending". A runtime that does not
	// declare it is never screen-read.
	ScreenPrompt Feature = "screen-prompt"
)

var runtimeID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// Descriptor is trusted, code-owned integration metadata. It declares support,
// not observed readiness or provider availability. No credentials belong here.
type Descriptor struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	ContractVersion string     `json:"contractVersion"`
	Profile         string     `json:"profile"`
	AuthModes       []AuthMode `json:"authModes"`
	Features        []Feature  `json:"features"`
	Cancellation    string     `json:"cancellation"`
	// RouteModelEvidence records bounded live observations, not a promise that
	// an external route will keep choosing the same upstream provider.
	RouteModelEvidence []RouteModelEvidence `json:"routeModelEvidence,omitempty"`
	ModelPrefix        string               `json:"-"`
	LegacyCatalogKey   string               `json:"legacyCatalogKey,omitempty"`
	LegacyVersionsKey  string               `json:"legacyVersionsKey,omitempty"`
	LegacyDefaultsKey  string               `json:"-"`
	HelmKey            string               `json:"-"`
	TranscriptPath     string               `json:"-"` // relative to persisted HOME
	TranscriptExchange string               `json:"-"` // trusted jq expression yielding one exchange
	// LoginFiles are the harness's own login files, relative to the persisted
	// HOME; an entry ending in "/" covers a whole directory. A disk restore
	// never copies them, so a restored agent cannot act on its source's login.
	LoginFiles                    []string `json:"-"`
	RequireCatalogContext         bool     `json:"-"`
	AuthFailureExitCode           int32    `json:"-"`
	AuthServiceFailureExitCode    int32    `json:"-"`
	CredentialSyncFailureExitCode int32    `json:"-"`
}

type RouteModelEvidence struct {
	Route          string            `json:"route"`
	Model          string            `json:"model"`
	HarnessVersion string            `json:"harnessVersion"`
	ObservedAt     string            `json:"observedAt"`
	Upstream       string            `json:"upstream"` // "unknown" unless observed in the local trace
	Outcomes       map[string]string `json:"outcomes"` // pass, fail, or untested per workflow
	EvidenceURL    string            `json:"evidenceUrl"`
}
type AuthMode struct {
	ID                  kyberv1.AgentAuthType `json:"id"`
	Name                string                `json:"name"`
	Flow                string                `json:"flow"`                 // api-key, authorization-code, device-code
	InputField          string                `json:"inputField,omitempty"` // existing request field, no value
	AuthorizationURL    string                `json:"authorizationUrl,omitempty"`
	AuthorizationParams map[string]string     `json:"authorizationParams,omitempty"`
	SecretSuffix        string                `json:"-"`
	ReauthorizePath     string                `json:"reauthorizePath,omitempty"`
	Channels            []string              `json:"channels,omitempty"`
}

func (m AuthMode) SupportsChannel(channel string) bool {
	for _, supported := range m.Channels {
		if supported == channel {
			return true
		}
	}
	return false
}

func (d Descriptor) Supports(f Feature) bool {
	for _, v := range d.Features {
		if v == f {
			return true
		}
	}
	return false
}
func (d Descriptor) Auth(mode kyberv1.AgentAuthType) (AuthMode, bool) {
	for _, m := range d.AuthModes {
		if m.ID == mode {
			return m, true
		}
	}
	return AuthMode{}, false
}
func (d Descriptor) Validate() error {
	if !runtimeID.MatchString(d.ID) || d.Name == "" || d.ContractVersion != ContractVersion || d.Profile != InteractiveProfile {
		return fmt.Errorf("invalid runtime descriptor")
	}
	if len(d.AuthModes) == 0 {
		return fmt.Errorf("runtime %s has no auth modes", d.ID)
	}
	seen := map[kyberv1.AgentAuthType]bool{}
	for _, m := range d.AuthModes {
		if m.ID == "" || m.SecretSuffix == "" || seen[m.ID] {
			return fmt.Errorf("runtime %s has invalid auth modes", d.ID)
		}
		seen[m.ID] = true
		channels := map[string]bool{}
		for _, channel := range m.Channels {
			if channel != "telegram" && channel != "discord" && channel != "slack" {
				return fmt.Errorf("runtime %s auth mode %s has invalid channel %q", d.ID, m.ID, channel)
			}
			if channels[channel] {
				return fmt.Errorf("runtime %s auth mode %s repeats channel %q", d.ID, m.ID, channel)
			}
			channels[channel] = true
		}
	}
	exitCodes := map[int32]string{}
	for _, failure := range []struct {
		name string
		code int32
	}{
		{name: "authentication", code: d.AuthFailureExitCode},
		{name: "authentication service", code: d.AuthServiceFailureExitCode},
		{name: "credential sync", code: d.CredentialSyncFailureExitCode},
	} {
		name, code := failure.name, failure.code
		if code < 0 {
			return fmt.Errorf("runtime %s has negative %s failure exit code", d.ID, name)
		}
		if code == 0 {
			continue
		}
		if code > 255 {
			return fmt.Errorf("runtime %s has out-of-range %s failure exit code %d", d.ID, name, code)
		}
		if code == RuntimeProbeFailureExitCode {
			return fmt.Errorf("runtime %s reuses reserved runtime probe exit code %d for %s failure", d.ID, code, name)
		}
		if previous, exists := exitCodes[code]; exists {
			return fmt.Errorf("runtime %s reuses exit code %d for %s and %s failures", d.ID, code, previous, name)
		}
		exitCodes[code] = name
	}
	return nil
}

// DescribedRuntime is separate from Runtime so old test doubles remain usable.
// Production discovery fails closed for an undescribed runtime.
type DescribedRuntime interface {
	Descriptor() Descriptor
	Authentication() Authentication
}

func Describe(id string) (Descriptor, bool) {
	rt, ok := Get(id)
	if !ok {
		return Descriptor{}, false
	}
	provider, ok := rt.(DescribedRuntime)
	if !ok {
		return Descriptor{}, false
	}
	d := provider.Descriptor()
	if d.ID != id || d.Validate() != nil {
		return Descriptor{}, false
	}
	d.AuthModes = append([]AuthMode(nil), d.AuthModes...)
	for i, m := range d.AuthModes {
		if m.AuthorizationParams != nil {
			params := map[string]string{}
			for k, v := range m.AuthorizationParams {
				params[k] = v
			}
			d.AuthModes[i].AuthorizationParams = params
		}
		d.AuthModes[i].Channels = append([]string(nil), m.Channels...)
	}
	d.Features = append([]Feature{}, d.Features...)
	d.RouteModelEvidence = append([]RouteModelEvidence(nil), d.RouteModelEvidence...)
	for i := range d.RouteModelEvidence {
		outcomes := make(map[string]string, len(d.RouteModelEvidence[i].Outcomes))
		for workflow, outcome := range d.RouteModelEvidence[i].Outcomes {
			outcomes[workflow] = outcome
		}
		d.RouteModelEvidence[i].Outcomes = outcomes
	}
	return d, true
}

// LoginFiles is every registered harness's login files, sorted. A restore
// skips all of them whatever runtime the archive came from.
func LoginFiles() []string {
	seen := map[string]bool{}
	for _, d := range Descriptors() {
		for _, f := range d.LoginFiles {
			seen[f] = true
		}
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func Descriptors() []Descriptor {
	out := []Descriptor{}
	for _, rt := range All() {
		if d, ok := Describe(rt.Type()); ok {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// AuthInput contains only request values selected by the API compatibility
// boundary. Authentication implementations own provider formats and exchange.
type AuthInput map[string]string
type AuthOptions struct{ TokenURL string }
type Credential struct {
	Suffix string
	Data   map[string][]byte
}
type Authentication interface {
	Validate(kyberv1.AgentAuthType, AuthInput) error
	Prepare(context.Context, kyberv1.AgentAuthType, AuthInput, AuthOptions) ([]Credential, error)
	Pending(kyberv1.AgentAuthType, map[string][]byte) bool
}

func AuthenticationFor(id string) (Authentication, bool) {
	rt, ok := Get(id)
	if !ok {
		return nil, false
	}
	p, ok := rt.(DescribedRuntime)
	if !ok {
		return nil, false
	}
	auth := p.Authentication()
	return auth, auth != nil
}
func CredentialName(id, name string, mode kyberv1.AgentAuthType) string {
	d, ok := Describe(id)
	if !ok {
		return ""
	}
	m, ok := d.Auth(mode)
	if !ok {
		return ""
	}
	return name + "-" + m.SecretSuffix
}
func TranscriptRoot(id, persistHome string) string {
	d, ok := Describe(id)
	if !ok || d.TranscriptPath == "" {
		return ""
	}
	return strings.TrimRight(persistHome, "/") + "/" + d.TranscriptPath
}

// AuthValidationError carries a compatibility field path without credential data.
type AuthValidationError struct{ Field, Message string }

func (e *AuthValidationError) Error() string { return e.Message }
