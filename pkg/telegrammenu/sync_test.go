package telegrammenu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
)

const (
	testNS    = "kyber-system"
	testToken = "123456:TEST-token-value"
	testBase  = "https://kyber.example"
)

// fakeTelegram stands in for api.telegram.org. It records every
// setChatMenuButton call and can be told to refuse a chat or go away.
type fakeTelegram struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	calls  []menuCall
	refuse map[int64]int // chat id -> error_code to answer with
	down   bool
}

type menuCall struct {
	Token string
	Chat  int64
	Type  string
	Text  string
	URL   string
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	t.Helper()
	f := &fakeTelegram{t: t, refuse: map[int64]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html>bad gateway</html>")
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/bot")
		token, method, _ := strings.Cut(path, "/")
		if method != "setChatMenuButton" {
			t.Errorf("unexpected Bot API method %q", method)
		}
		var body struct {
			ChatID     int64 `json:"chat_id"`
			MenuButton struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				WebApp struct {
					URL string `json:"url"`
				} `json:"web_app"`
			} `json:"menu_button"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		if code, ok := f.refuse[body.ChatID]; ok {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": code, "description": "Bad Request: chat not found"})
			return
		}
		f.calls = append(f.calls, menuCall{Token: token, Chat: body.ChatID,
			Type: body.MenuButton.Type, Text: body.MenuButton.Text, URL: body.MenuButton.WebApp.URL})
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// take returns the calls made since the last take.
func (f *fakeTelegram) take() []menuCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeTelegram) setRefuse(chat int64, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if code == 0 {
		delete(f.refuse, chat)
		return
	}
	f.refuse[chat] = code
}

func (f *fakeTelegram) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := kyberv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func telegramAgent(name string, enabled bool) *kyberv1.Agent {
	ag := &kyberv1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS}}
	ag.Spec.Secrets.TelegramEnabled = enabled
	return ag
}

func telegramSecret(agentName, token, users string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: agentName + "-telegram", Namespace: testNS},
		Data: map[string][]byte{
			"token":            []byte(token),
			"allowed-user-ids": []byte(users),
		},
	}
}

func newSyncer(t *testing.T, tg *fakeTelegram, publicURL string, objs ...client.Object) (*Syncer, client.Client) {
	t.Helper()
	k8s := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
	return &Syncer{Client: k8s, Namespace: testNS, PublicURL: publicURL, Telegram: NewClient(tg.srv.URL)}, k8s
}

func getSecret(t *testing.T, k8s client.Client, name string) *corev1.Secret {
	t.Helper()
	sec := &corev1.Secret{}
	if err := k8s.Get(context.Background(), types.NamespacedName{Namespace: testNS, Name: name}, sec); err != nil {
		t.Fatalf("get secret %s: %v", name, err)
	}
	return sec
}

func setUsers(t *testing.T, k8s client.Client, name, users string) {
	t.Helper()
	sec := getSecret(t, k8s, name)
	sec.Data["allowed-user-ids"] = []byte(users)
	if err := k8s.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
}

func chats(calls []menuCall, typ string) []int64 {
	var out []int64
	for _, c := range calls {
		if c.Type == typ {
			out = append(out, c.Chat)
		}
	}
	slices.Sort(out)
	return out
}

func TestSync_SetsButtonForEveryAllowedUser(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase+"/", ag, telegramSecret("han", testToken, "111, 222"))

	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	calls := tg.take()
	if got := chats(calls, "web_app"); !slices.Equal(got, []int64{111, 222}) {
		t.Fatalf("web_app chats = %v, want [111 222]", got)
	}
	for _, c := range calls {
		if c.Token != testToken || c.Text != ButtonText || c.URL != testBase+"/agents/han?from=telegram" {
			t.Errorf("call = %+v, want token/text/url for han's console page", c)
		}
	}
	if st := s.Status(ag, getSecret(t, k8s, "han-telegram")); st.State != StateActive {
		t.Errorf("Status = %+v, want active", st)
	}
}

func TestSync_SteadyStateMakesNoTelegramCalls(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, _ := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))

	for i := 0; i < 3; i++ {
		if err := s.Sync(context.Background(), ag); err != nil {
			t.Fatalf("Sync %d: %v", i, err)
		}
	}
	if calls := tg.take(); len(calls) != 1 {
		t.Fatalf("got %d Telegram calls over three passes, want 1: %+v", len(calls), calls)
	}
}

func TestSync_AllowlistChange_AddsAndRemoves(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111,222"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.take()

	setUsers(t, k8s, "han-telegram", "222,333")
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	calls := tg.take()
	if got := chats(calls, "web_app"); !slices.Equal(got, []int64{333}) {
		t.Errorf("set for %v, want only the added user [333]", got)
	}
	if got := chats(calls, "default"); !slices.Equal(got, []int64{111}) {
		t.Errorf("reset for %v, want only the removed user [111]", got)
	}
}

func TestSync_PublicURLChange_RepointsEveryButton(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, _ := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111,222"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.take()

	s.PublicURL = "https://moved.example"
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	calls := tg.take()
	if got := chats(calls, "web_app"); !slices.Equal(got, []int64{111, 222}) {
		t.Fatalf("re-pointed %v, want [111 222]", got)
	}
	if calls[0].URL != "https://moved.example/agents/han?from=telegram" {
		t.Errorf("url = %q", calls[0].URL)
	}
}

func TestSync_NoPublicHTTPSAddress_SetsNothingAndRemovesExisting(t *testing.T) {
	for _, base := range []string{"", "http://kyber.internal", "not a url"} {
		t.Run(base, func(t *testing.T) {
			tg := newFakeTelegram(t)
			ag := telegramAgent("han", true)
			s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))
			if err := s.Sync(context.Background(), ag); err != nil {
				t.Fatal(err)
			}
			tg.take()

			s.PublicURL = base
			if err := s.Sync(context.Background(), ag); err != nil {
				t.Fatal(err)
			}
			calls := tg.take()
			if len(chats(calls, "web_app")) != 0 {
				t.Errorf("set a button with no page to open: %+v", calls)
			}
			if got := chats(calls, "default"); !slices.Equal(got, []int64{111}) {
				t.Errorf("reset %v, want [111]", got)
			}
			sec := getSecret(t, k8s, "han-telegram")
			if _, ok := sec.Annotations[AppliedAnnotation]; ok {
				t.Errorf("record left behind: %q", sec.Annotations[AppliedAnnotation])
			}
			if st := s.Status(ag, sec); st.State != StateUnavailable {
				t.Errorf("Status = %+v, want unavailable", st)
			}
		})
	}
}

func TestSync_TelegramDisabled_RemovesButton(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, _ := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.take()

	ag.Spec.Secrets.TelegramEnabled = false
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	if got := chats(tg.take(), "default"); !slices.Equal(got, []int64{111}) {
		t.Errorf("reset %v, want [111]", got)
	}
}

func TestSync_UserWhoHasNotMessagedTheBot_IsRetriedUntilAccepted(t *testing.T) {
	tg := newFakeTelegram(t)
	tg.setRefuse(222, http.StatusBadRequest)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111,222"))

	if err := s.Sync(context.Background(), ag); err == nil {
		t.Fatal("Sync returned nil while one user was refused")
	}
	if got := chats(tg.take(), "web_app"); !slices.Equal(got, []int64{111}) {
		t.Fatalf("set %v, want [111]", got)
	}
	if st := s.Status(ag, getSecret(t, k8s, "han-telegram")); st.State != StatePending {
		t.Errorf("Status = %+v, want pending", st)
	}

	// The user messages the bot; Telegram now accepts the chat.
	tg.setRefuse(222, 0)
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatalf("Sync after the chat exists: %v", err)
	}
	if got := chats(tg.take(), "web_app"); !slices.Equal(got, []int64{222}) {
		t.Errorf("set %v, want only the previously refused user [222]", got)
	}
	if st := s.Status(ag, getSecret(t, k8s, "han-telegram")); st.State != StateActive {
		t.Errorf("Status = %+v, want active", st)
	}
}

func TestSync_TelegramUnreachable_ReportsErrorAndRecoversLater(t *testing.T) {
	tg := newFakeTelegram(t)
	tg.setDown(true)
	ag := telegramAgent("han", true)
	s, _ := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))

	err := s.Sync(context.Background(), ag)
	if err == nil {
		t.Fatal("Sync returned nil while Telegram was down")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error leaks the bot token: %v", err)
	}

	tg.setDown(false)
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatalf("Sync after recovery: %v", err)
	}
	if got := chats(tg.take(), "web_app"); !slices.Equal(got, []int64{111}) {
		t.Errorf("set %v, want [111]", got)
	}
}

func TestSync_RemovalThatFails_IsRememberedAndRetried(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111,222"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.take()

	setUsers(t, k8s, "han-telegram", "111")
	tg.setDown(true)
	if err := s.Sync(context.Background(), ag); err == nil {
		t.Fatal("Sync returned nil while the removal could not be sent")
	}
	tg.setDown(false)
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	if got := chats(tg.take(), "default"); !slices.Equal(got, []int64{222}) {
		t.Errorf("reset %v, want the removed user [222] once Telegram is back", got)
	}
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	if calls := tg.take(); len(calls) != 0 {
		t.Errorf("kept calling Telegram after everything was in step: %+v", calls)
	}
}

func TestSync_ReplacedBot_GetsItsOwnButtons(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.take()

	sec := getSecret(t, k8s, "han-telegram")
	sec.Data["token"] = []byte("999:other-bot")
	if err := k8s.Update(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	calls := tg.take()
	if len(calls) != 1 || calls[0].Token != "999:other-bot" || calls[0].Type != "web_app" {
		t.Fatalf("calls = %+v, want one web_app call with the new bot's token", calls)
	}
}

func TestSync_NoSecretOrNoToken_IsANoOp(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, _ := newSyncer(t, tg, testBase, ag)
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatalf("Sync without a Secret: %v", err)
	}
	other := telegramAgent("leia", true)
	s2, _ := newSyncer(t, tg, testBase, other, telegramSecret("leia", "", "111"))
	if err := s2.Sync(context.Background(), other); err != nil {
		t.Fatalf("Sync without a token: %v", err)
	}
	if calls := tg.take(); len(calls) != 0 {
		t.Errorf("called Telegram with nothing to speak for: %+v", calls)
	}
}

func TestRemove_ResetsEveryRecordedChatWithTheStoredToken(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111,222"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.take()

	s.Remove(context.Background(), getSecret(t, k8s, "han-telegram"))
	calls := tg.take()
	if got := chats(calls, "default"); !slices.Equal(got, []int64{111, 222}) {
		t.Fatalf("reset %v, want [111 222]", got)
	}
	if calls[0].Token != testToken {
		t.Errorf("reset used token %q", calls[0].Token)
	}
}

func TestRemove_NothingRecorded_MakesNoCalls(t *testing.T) {
	tg := newFakeTelegram(t)
	s, _ := newSyncer(t, tg, testBase)
	s.Remove(context.Background(), telegramSecret("han", testToken, "111"))
	s.Remove(context.Background(), nil)
	if calls := tg.take(); len(calls) != 0 {
		t.Errorf("calls = %+v, want none", calls)
	}
}

func TestRemove_TelegramUnreachable_DoesNotPanicOrBlock(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	tg.setDown(true)
	s.Remove(context.Background(), getSecret(t, k8s, "han-telegram"))
}

func TestSyncAll_CoversEveryEnabledAgentAndIsIdempotent(t *testing.T) {
	tg := newFakeTelegram(t)
	s, _ := newSyncer(t, tg, testBase,
		telegramAgent("han", true), telegramSecret("han", testToken, "111"),
		telegramAgent("leia", true), telegramSecret("leia", "222:leia", "111,333"),
		telegramAgent("luke", false), telegramSecret("luke", "333:luke", "111"),
		telegramAgent("chewie", true), // enabled but never given a bot
	)

	s.SyncAll(context.Background())
	calls := tg.take()
	if len(calls) != 3 {
		t.Fatalf("got %d calls, want 3 (han x1, leia x2): %+v", len(calls), calls)
	}
	for _, c := range calls {
		if c.Token == "333:luke" {
			t.Errorf("set a button for an agent with Telegram off: %+v", c)
		}
	}

	s.SyncAll(context.Background())
	if calls := tg.take(); len(calls) != 0 {
		t.Errorf("second pass made %d calls, want 0", len(calls))
	}
}

func TestNilSyncer_IsSafe(t *testing.T) {
	var s *Syncer
	if err := s.Sync(context.Background(), telegramAgent("han", true)); err != nil {
		t.Fatal(err)
	}
	s.Remove(context.Background(), telegramSecret("han", testToken, "111"))
	s.SyncAll(context.Background())
	if got := s.PageURL("han"); got != "" {
		t.Errorf("PageURL = %q", got)
	}
	if st := s.Status(telegramAgent("han", true), telegramSecret("han", testToken, "111")); st != (Status{}) {
		t.Errorf("Status = %+v", st)
	}
}

func TestStatus_NoBot_IsZero(t *testing.T) {
	s := &Syncer{PublicURL: testBase}
	if st := s.Status(telegramAgent("han", false), telegramSecret("han", testToken, "111")); st != (Status{}) {
		t.Errorf("Status with Telegram off = %+v, want zero", st)
	}
	if st := s.Status(telegramAgent("han", true), nil); st != (Status{}) {
		t.Errorf("Status without a Secret = %+v, want zero", st)
	}
}

func TestClient_ErrorsNeverContainTheToken(t *testing.T) {
	// A server that is already closed produces a transport error, which
	// net/http words with the full request URL — token included.
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	c := NewClient(srv.URL)

	err := c.SetWebApp(context.Background(), testToken, "111", ButtonText, testBase+"/agents/han")
	if err == nil {
		t.Fatal("expected a transport error")
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "/bot") {
		t.Fatalf("transport error leaks the request URL: %v", err)
	}

	tg := newFakeTelegram(t)
	tg.setRefuse(111, http.StatusForbidden)
	err = NewClient(tg.srv.URL).Reset(context.Background(), testToken, "111")
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("API error = %v, want a token-free refusal", err)
	}
}

func TestClient_RejectsNonNumericUserID(t *testing.T) {
	tg := newFakeTelegram(t)
	if err := NewClient(tg.srv.URL).Reset(context.Background(), testToken, "not-a-number"); err == nil {
		t.Fatal("expected an error")
	}
	if calls := tg.take(); len(calls) != 0 {
		t.Errorf("sent a request for an unusable chat id: %+v", calls)
	}
}

// lossyBot applies every call it receives, but for one chat it never answers:
// Telegram did the work and the reply was lost. It tracks what each chat
// actually shows, which is what the operator would see.
type lossyBot struct {
	srv   *httptest.Server
	mu    sync.Mutex
	state map[int64]string // chat -> button type now showing
	mute  int64
}

func newLossyBot(t *testing.T, mute int64) *lossyBot {
	t.Helper()
	b := &lossyBot{state: map[int64]string{}, mute: mute}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID     int64 `json:"chat_id"`
			MenuButton struct {
				Type string `json:"type"`
			} `json:"menu_button"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.state[body.ChatID] = body.MenuButton.Type
		mute := b.mute
		b.mu.Unlock()
		if body.ChatID == mute {
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *lossyBot) showing(chat int64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state[chat]
}

func (b *lossyBot) setMute(chat int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mute = chat
}

// A timeout does not prove the button was not set. If the user then leaves the
// allowlist, the chat must still be cleaned up.
func TestSync_SetWhoseReplyWasLost_IsStillRemovedWhenTheUserLeaves(t *testing.T) {
	bot := newLossyBot(t, 222)
	ag := telegramAgent("han", true)
	k8s := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(ag, telegramSecret("han", testToken, "111,222")).Build()
	s := &Syncer{Client: k8s, Namespace: testNS, PublicURL: testBase,
		Telegram: &Client{BaseURL: bot.srv.URL, HTTP: &http.Client{Timeout: 300 * time.Millisecond}}}

	if err := s.Sync(context.Background(), ag); err == nil {
		t.Fatal("expected the lost reply to surface as an error")
	}
	if st := s.Status(ag, getSecret(t, k8s, "han-telegram")); st.State != StatePending {
		t.Errorf("Status = %+v, want pending while one set is unconfirmed", st)
	}

	bot.setMute(0)
	setUsers(t, k8s, "han-telegram", "111")
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	if got := bot.showing(222); got != "default" {
		t.Errorf("chat 222 left the allowlist but still shows %q", got)
	}
}

// When the caller's time budget runs out mid-pass, what was already set must
// still be recorded, or a later pass cannot undo it.
func TestSync_BudgetExpiresMidPass_StillRecordsWhatWasSet(t *testing.T) {
	bot := newLossyBot(t, 222)
	ag := telegramAgent("han", true)
	k8s := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(ag, telegramSecret("han", testToken, "111,222,333")).
		WithInterceptorFuncs(interceptor.Funcs{
			// A real client refuses a request whose context has ended; the fake ignores it.
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return c.Patch(ctx, obj, p, opts...)
			},
		}).Build()
	s := &Syncer{Client: k8s, Namespace: testNS, PublicURL: testBase, Telegram: NewClient(bot.srv.URL)}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	start := time.Now()
	err := s.Sync(ctx, ag)
	cancel()
	if err == nil {
		t.Fatal("expected an error when the budget expired")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Sync took %s against a 300ms budget", elapsed)
	}
	if got := bot.showing(333); got != "" {
		t.Errorf("chat 333 was called after the budget expired (shows %q)", got)
	}

	bot.setMute(0)
	setUsers(t, k8s, "han-telegram", "444")
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []int64{111, 222} {
		if got := bot.showing(chat); got != "default" {
			t.Errorf("chat %d left the allowlist but still shows %q", chat, got)
		}
	}
	if got := bot.showing(444); got != "web_app" {
		t.Errorf("chat 444 shows %q, want web_app", got)
	}
}

// "0123" and "123" are one chat. Rewriting the allowlist between them must not
// remove the button it has just confirmed.
func TestSync_UserIDsAreCanonical(t *testing.T) {
	bot := newLossyBot(t, 0)
	ag := telegramAgent("han", true)
	k8s := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(ag, telegramSecret("han", testToken, "0123, 123")).Build()
	s := &Syncer{Client: k8s, Namespace: testNS, PublicURL: testBase, Telegram: NewClient(bot.srv.URL)}

	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	setUsers(t, k8s, "han-telegram", "123")
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	sec := getSecret(t, k8s, "han-telegram")
	if got := bot.showing(123); got != "web_app" || s.Status(ag, sec).State != StateActive {
		t.Errorf("chat 123 shows %q, status %+v, record %s", got, s.Status(ag, sec), sec.Annotations[AppliedAnnotation])
	}
	if got := splitUsers("0123, 123, abc, 99999999999999999999, -5, 0, 7"); !slices.Equal(got, []string{"123", "7"}) {
		t.Errorf("splitUsers = %v, want [123 7]", got)
	}
}

// An agent held for a disk import is not an agent yet, and one held for an
// export must not be disturbed: either way the pass leaves it alone.
func TestSync_HeldAgent_IsLeftAlone(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	ag.Annotations = map[string]string{kyberv1.AnnotationArchiveHold: "job-1"}
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))

	s.SyncAll(context.Background())
	if calls := tg.take(); len(calls) != 0 {
		t.Fatalf("called Telegram for a held agent: %+v", calls)
	}

	// Hold released: the next pass sets the button.
	fresh := &kyberv1.Agent{}
	if err := k8s.Get(context.Background(), types.NamespacedName{Namespace: testNS, Name: "han"}, fresh); err != nil {
		t.Fatal(err)
	}
	fresh.Annotations = nil
	if err := k8s.Update(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	s.SyncAll(context.Background())
	if got := chats(tg.take(), "web_app"); !slices.Equal(got, []int64{111}) {
		t.Errorf("set %v after the hold was released, want [111]", got)
	}
}

// If the Secret outlives a removal (its delete failed), the record must not go
// on claiming buttons that are gone, or a re-enable would set nothing.
func TestRemove_ClearsTheRecord_SoAReenableSetsTheButtonAgain(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	s, k8s := newSyncer(t, tg, testBase, ag, telegramSecret("han", testToken, "111"))
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	s.Remove(context.Background(), getSecret(t, k8s, "han-telegram"))
	tg.take()

	if _, ok := getSecret(t, k8s, "han-telegram").Annotations[AppliedAnnotation]; ok {
		t.Fatal("record still present after a successful removal")
	}
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatal(err)
	}
	if got := chats(tg.take(), "web_app"); !slices.Equal(got, []int64{111}) {
		t.Errorf("set %v on re-enable, want [111]", got)
	}
}

// Two writers must not silently overwrite each other's record.
func TestSync_ConcurrentWriter_LosesCleanlyAndRecovers(t *testing.T) {
	tg := newFakeTelegram(t)
	ag := telegramAgent("han", true)
	raced := false
	var k8s client.Client
	k8s = fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(ag, telegramSecret("han", testToken, "111")).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				if !raced {
					// Another writer gets in between this Sync's read and write.
					raced = true
					other := &corev1.Secret{}
					if err := c.Get(ctx, client.ObjectKeyFromObject(obj), other); err != nil {
						return err
					}
					other.Labels = map[string]string{"touched": "by-another-writer"}
					if err := c.Update(ctx, other); err != nil {
						return err
					}
				}
				return c.Patch(ctx, obj, p, opts...)
			},
		}).Build()
	s := &Syncer{Client: k8s, Namespace: testNS, PublicURL: testBase, Telegram: NewClient(tg.srv.URL)}

	if err := s.Sync(context.Background(), ag); err == nil {
		t.Fatal("expected the losing write to be reported, not applied over the other writer")
	}
	if err := s.Sync(context.Background(), ag); err != nil {
		t.Fatalf("next pass: %v", err)
	}
	sec := getSecret(t, k8s, "han-telegram")
	if st := s.Status(ag, sec); st.State != StateActive {
		t.Errorf("Status = %+v, want active after the retry", st)
	}
	if sec.Labels["touched"] != "by-another-writer" {
		t.Error("the other writer's change was lost")
	}
}

// The button URL marks the open as coming from Telegram so the console leaves
// out its own navigation bars. The name is path-escaped; the marker is fixed.
func TestPageURL_MarksTelegramOpen(t *testing.T) {
	for _, tc := range []struct {
		name, base, agent, want string
	}{
		{"plain", "https://kyber.example", "han", "https://kyber.example/agents/han?from=telegram"},
		{"trailing slash and spaces", " https://kyber.example/ ", "han", "https://kyber.example/agents/han?from=telegram"},
		{"sub-path", "https://example.com/kyber", "r2-d2", "https://example.com/kyber/agents/r2-d2?from=telegram"},
		{"escaped name", "https://kyber.example", "a b?c", "https://kyber.example/agents/a%20b%3Fc?from=telegram"},
		{"not https", "http://kyber.internal", "han", ""},
		{"empty", "", "han", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Syncer{PublicURL: tc.base}
			if got := s.PageURL(tc.agent); got != tc.want {
				t.Errorf("PageURL(%q) with base %q = %q, want %q", tc.agent, tc.base, got, tc.want)
			}
		})
	}
}
