package telegrammenu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/controllers/agent"
)

const (
	// ButtonText is the label Telegram shows on the button.
	ButtonText = "Console"

	// AppliedAnnotation, on an agent's "<name>-telegram" Secret, records which
	// chats currently carry the button and where it points. It is what makes
	// the sync idempotent (a steady state makes no Telegram calls) and what
	// lets Kyber take the button away from a user who leaves the allowlist.
	AppliedAnnotation = "kyber.io/telegram-console-button"

	// DefaultInterval is how often every agent is re-checked. The first pass
	// runs at startup, which is what gives existing agents the button after an
	// upgrade and re-points every button after the public URL changes. Later
	// passes retry anything Telegram refused, such as a user who had not yet
	// messaged the bot.
	DefaultInterval = 5 * time.Minute

	// RequestBudget bounds the Telegram work done inside one API request or
	// one agent deletion, so an unreachable Telegram delays an operator by
	// seconds and never fails what they asked for.
	RequestBudget = 8 * time.Second

	// recordWriteTimeout bounds writing the AppliedAnnotation.
	recordWriteTimeout = 3 * time.Second

	telegramSecretSuffix = "-telegram"
)

// Button states reported to the console.
const (
	StateActive      = "active"
	StatePending     = "pending"
	StateUnavailable = "unavailable"
)

// Status is the button's state for one agent, derived from stored state only.
type Status struct {
	State  string
	Detail string
}

// applied is the AppliedAnnotation payload.
type applied struct {
	// Bot fingerprints the token the record was written under, so a replaced
	// bot is not mistaken for one that already has its buttons.
	Bot string `json:"bot"`
	// URL is what the buttons in Users open.
	URL string `json:"url,omitempty"`
	// Users are the chats known to carry the button.
	Users []string `json:"users,omitempty"`
	// Stale are chats that should have lost the button but where Telegram
	// could not be reached to remove it.
	Stale []string `json:"stale,omitempty"`
}

func (a applied) empty() bool { return len(a.Users) == 0 && len(a.Stale) == 0 }

// Syncer applies and removes the console button. A nil *Syncer is valid and
// does nothing, so callers need no feature check.
type Syncer struct {
	// Client reads agents and reads/patches their Telegram Secrets.
	Client client.Client
	// Reader, when set, is used to read the Telegram Secret instead of
	// Client. Pass an uncached reader (mgr.GetAPIReader()).
	Reader client.Reader
	// Namespace holds the agents.
	Namespace string
	// PublicURL is the console's externally reachable address
	// (KYBER_PUBLIC_URL). Telegram only opens HTTPS pages, so anything else
	// means no button.
	PublicURL string
	// Telegram is the Bot API client.
	Telegram *Client
	// Interval overrides DefaultInterval when positive.
	Interval time.Duration
	// Logger receives failures. Nil means slog.Default.
	Logger *slog.Logger

	mu         sync.Mutex
	lastFail   map[string]string
	agentLocks map[string]*sync.Mutex
}

// PageURL is the console page the button opens for agentName, or "" when this
// installation has no public HTTPS address to open. The from=telegram
// parameter tells the console it was opened inside Telegram, so it leaves out
// its own navigation bars; it is display-only and carries no authority.
func (s *Syncer) PageURL(agentName string) string {
	if s == nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return base + "/agents/" + url.PathEscape(agentName) + "?from=telegram"
}

// Sync brings the buttons for one agent in line with its stored Telegram
// configuration: set for every allowed user, removed for users no longer
// allowed, and removed for everyone when Telegram is off or there is no page
// to open. It only calls Telegram for what differs from the last recorded
// result. A returned error means some chats are still out of step; the next
// Sync retries them.
//
// An agent held for a disk export or import is left exactly as it is: an
// import is not an agent yet, and an export must not disturb a working one.
func (s *Syncer) Sync(ctx context.Context, ag *kyberv1.Agent) error {
	if s == nil || s.Client == nil || s.Telegram == nil || ag == nil {
		return nil
	}
	if ag.Annotations[kyberv1.AnnotationArchiveHold] != "" {
		return nil
	}
	unlock := s.lockAgent(ag.Name)
	defer unlock()

	sec := &corev1.Secret{}
	key := types.NamespacedName{Namespace: s.namespaceFor(ag), Name: ag.Name + telegramSecretSuffix}
	if err := s.reader().Get(ctx, key, sec); err != nil {
		if k8serrors.IsNotFound(err) {
			return nil // no bot, so no button to manage
		}
		return fmt.Errorf("fetching telegram secret: %w", err)
	}
	token := string(sec.Data[agent.TelegramTokenKey])
	if token == "" {
		return nil
	}

	want := ""
	if ag.Spec.Secrets.TelegramEnabled && ag.DeletionTimestamp.IsZero() {
		want = s.PageURL(ag.Name)
	}
	users := splitUsers(string(sec.Data[agent.TelegramAllowedUserIDsKey]))

	prev := readApplied(sec)
	fp := fingerprint(token)
	if prev.Bot != fp {
		// The record describes another bot. Nothing is known about this one.
		prev = applied{}
	}
	// had is every chat that may be showing a button right now.
	had := append(slices.Clone(prev.Users), prev.Stale...)

	next := applied{Bot: fp, URL: want}
	var errs []error

	// Chats that should carry the button.
	if want != "" {
		for _, u := range users {
			if prev.URL == want && slices.Contains(prev.Users, u) {
				next.Users = append(next.Users, u)
				continue
			}
			if ctx.Err() != nil {
				// Out of time. Whatever this chat showed before, it still shows.
				if slices.Contains(had, u) {
					next.Stale = append(next.Stale, u)
				}
				continue
			}
			err := s.Telegram.SetWebApp(ctx, token, u, ButtonText, want)
			if err == nil {
				next.Users = append(next.Users, u)
				continue
			}
			errs = append(errs, err)
			// Only a refusal from Telegram proves the button was not set. A
			// timeout or dropped connection may have lost the reply to a call
			// that worked, so the chat is remembered as possibly carrying a
			// button: if this user leaves the allowlist before a set is
			// confirmed, it still gets removed.
			var apiErr *APIError
			if slices.Contains(had, u) || !errors.As(err, &apiErr) {
				next.Stale = append(next.Stale, u)
			}
		}
	}

	// Chats that may carry the button and should not.
	for _, u := range had {
		if slices.Contains(next.Users, u) || slices.Contains(next.Stale, u) {
			continue
		}
		if ctx.Err() != nil {
			next.Stale = append(next.Stale, u)
			continue
		}
		if err := s.Telegram.Reset(ctx, token, u); err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Permanent() {
				continue // the chat or the bot is gone; nothing is left to remove
			}
			errs = append(errs, err)
			next.Stale = append(next.Stale, u)
		}
	}
	if err := ctx.Err(); err != nil && len(errs) == 0 {
		errs = append(errs, fmt.Errorf("syncing telegram console button: %w", err))
	}

	if err := s.writeApplied(ctx, sec, next); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Remove takes the button away from every chat recorded on sec, using the
// token in sec. Call it BEFORE deleting the Secret or replacing its token:
// afterwards nothing can speak for that bot. Best-effort — a button Telegram
// could not be reached to remove is only a link to the console.
func (s *Syncer) Remove(ctx context.Context, sec *corev1.Secret) {
	if s == nil || s.Telegram == nil || sec == nil {
		return
	}
	token := string(sec.Data[agent.TelegramTokenKey])
	prev := readApplied(sec)
	if token == "" || prev.Bot != fingerprint(token) {
		return
	}
	next := applied{Bot: prev.Bot, URL: prev.URL}
	for _, u := range append(slices.Clone(prev.Users), prev.Stale...) {
		if ctx.Err() == nil {
			err := s.Telegram.Reset(ctx, token, u)
			var apiErr *APIError
			if err == nil || (errors.As(err, &apiErr) && apiErr.Permanent()) {
				continue
			}
		}
		next.Stale = append(next.Stale, u)
	}
	if len(next.Stale) > 0 {
		s.logger().Warn("telegram console button: could not remove the button from every chat; it stays as a link to the console",
			"secret", sec.Name, "chats", len(next.Stale))
	}
	// The Secret usually disappears next, but if that delete fails the record
	// must not claim buttons that are gone. Skipped quietly when sec is no
	// longer the stored object (deleted, or its token just replaced).
	if s.Client != nil {
		_ = s.writeApplied(ctx, sec.DeepCopy(), next)
	}
}

// Status reports the button's state for an agent from its stored Telegram
// Secret data and annotations. It makes no Telegram call. The zero Status
// means the agent has no bot.
func (s *Syncer) Status(ag *kyberv1.Agent, sec *corev1.Secret) Status {
	if s == nil || ag == nil || sec == nil || !ag.Spec.Secrets.TelegramEnabled {
		return Status{}
	}
	token := string(sec.Data[agent.TelegramTokenKey])
	if token == "" {
		return Status{}
	}
	want := s.PageURL(ag.Name)
	if want == "" {
		return Status{State: StateUnavailable,
			Detail: "This Kyber installation has no public HTTPS address, so there is no console page for Telegram to open."}
	}
	users := splitUsers(string(sec.Data[agent.TelegramAllowedUserIDsKey]))
	prev := readApplied(sec)
	missing := 0
	for _, u := range users {
		if prev.Bot != fingerprint(token) || prev.URL != want || !slices.Contains(prev.Users, u) {
			missing++
		}
	}
	if missing == 0 && len(users) > 0 {
		return Status{State: StateActive}
	}
	return Status{State: StatePending,
		Detail: "Telegram has not accepted the button for every allowed user yet. The usual cause is a user who has not messaged the bot. Kyber retries every few minutes."}
}

// Start runs the startup pass and then re-checks every agent on Interval until
// ctx ends. Register it as a leader-only manager Runnable.
func (s *Syncer) Start(ctx context.Context) error {
	if s == nil {
		return nil
	}
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	s.SyncAll(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.SyncAll(ctx)
		}
	}
}

// SyncAll runs Sync for every agent with Telegram enabled.
func (s *Syncer) SyncAll(ctx context.Context) {
	if s == nil || s.Client == nil {
		return
	}
	list := &kyberv1.AgentList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		s.logger().Warn("telegram console button: listing agents", "error", err)
		return
	}
	for i := range list.Items {
		ag := &list.Items[i]
		if !ag.Spec.Secrets.TelegramEnabled {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		s.report(ag.Name, s.Sync(ctx, ag))
	}
}

// report logs a failure once per distinct cause per agent. A cluster that
// cannot reach Telegram would otherwise warn for every agent on every pass.
func (s *Syncer) report(agentName string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastFail == nil {
		s.lastFail = map[string]string{}
	}
	if err == nil {
		if _, failing := s.lastFail[agentName]; failing {
			delete(s.lastFail, agentName)
			s.logger().Info("telegram console button: in step again", "agent", agentName)
		}
		return
	}
	msg := err.Error()
	if s.lastFail[agentName] == msg {
		s.logger().Debug("telegram console button: still out of step", "agent", agentName, "error", msg)
		return
	}
	s.lastFail[agentName] = msg
	s.logger().Warn("telegram console button: out of step; will retry", "agent", agentName, "error", msg)
}

func (s *Syncer) writeApplied(ctx context.Context, sec *corev1.Secret, next applied) error {
	value := ""
	if !next.empty() {
		raw, err := json.Marshal(next)
		if err != nil {
			return fmt.Errorf("encoding button record: %w", err)
		}
		value = string(raw)
	}
	if sec.Annotations[AppliedAnnotation] == value {
		return nil
	}
	// The optimistic lock makes a concurrent writer (another replica, the
	// leader's pass) lose cleanly instead of overwriting a record it never
	// saw; the loser's next Sync starts from the winner's record.
	patch := client.MergeFromWithOptions(sec.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if value == "" {
		delete(sec.Annotations, AppliedAnnotation)
	} else {
		if sec.Annotations == nil {
			sec.Annotations = map[string]string{}
		}
		sec.Annotations[AppliedAnnotation] = value
	}
	// The record is what lets a later pass undo this one, so it is written
	// even when the caller's time budget ran out during the Telegram calls.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordWriteTimeout)
	defer cancel()
	if err := s.Client.Patch(writeCtx, sec, patch); err != nil {
		return fmt.Errorf("recording button state: %w", err)
	}
	return nil
}

// reader returns where the Telegram Secret is read from. Reader, when set,
// bypasses the informer cache: a Sync often runs in the same request that
// just wrote the Secret, and a cached read could still show the old one.
func (s *Syncer) reader() client.Reader {
	if s.Reader != nil {
		return s.Reader
	}
	return s.Client
}

// lockAgent serializes Sync for one agent within this process.
func (s *Syncer) lockAgent(name string) (unlock func()) {
	s.mu.Lock()
	if s.agentLocks == nil {
		s.agentLocks = map[string]*sync.Mutex{}
	}
	l, ok := s.agentLocks[name]
	if !ok {
		l = &sync.Mutex{}
		s.agentLocks[name] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s *Syncer) namespaceFor(ag *kyberv1.Agent) string {
	if ag.Namespace != "" {
		return ag.Namespace
	}
	return s.Namespace
}

func (s *Syncer) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func readApplied(sec *corev1.Secret) applied {
	var a applied
	if raw := sec.Annotations[AppliedAnnotation]; raw != "" {
		// A record that does not parse is treated as no record: every chat is
		// set again, which is safe because setting is idempotent.
		_ = json.Unmarshal([]byte(raw), &a)
	}
	return a
}

// fingerprint identifies a bot token without storing it a second time.
func fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

// splitUsers parses the stored allowlist into canonical decimal ids, dropping
// duplicates and anything that is not a 64-bit integer. Canonical matters:
// "0123" and "123" are one chat, and the record compares ids as strings.
func splitUsers(csv string) []string {
	var out []string
	for _, part := range strings.Split(csv, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		if p := strconv.FormatInt(id, 10); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
