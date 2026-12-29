package api_test

// The "Console" menu button on an agent's Telegram bot (MAT-236): these tests
// pin WHEN the API sets and removes it. The sync rules themselves are tested
// in pkg/telegrammenu.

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

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/matty-v/kyber/internal/testutil"
	"github.com/matty-v/kyber/pkg/api"
	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/telegrammenu"
)

// botAPICall is one setChatMenuButton request as the fake Bot API saw it.
type botAPICall struct {
	Token string
	Chat  int64
	Type  string // "web_app" sets the button, "default" removes it
	URL   string
}

// fakeBotAPI stands in for api.telegram.org.
type fakeBotAPI struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []botAPICall
	down  bool
}

func newFakeBotAPI(t *testing.T) *fakeBotAPI {
	t.Helper()
	f := &fakeBotAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		token, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
		var body struct {
			ChatID     int64 `json:"chat_id"`
			MenuButton struct {
				Type   string `json:"type"`
				WebApp struct {
					URL string `json:"url"`
				} `json:"web_app"`
			} `json:"menu_button"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.calls = append(f.calls, botAPICall{Token: token, Chat: body.ChatID, Type: body.MenuButton.Type, URL: body.MenuButton.WebApp.URL})
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBotAPI) take() []botAPICall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeBotAPI) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func buildConsoleButtonHarness(t *testing.T, publicURL string, objs ...runtime.Object) (*commsHarness, *fakeBotAPI) {
	t.Helper()
	bot := newFakeBotAPI(t)
	fakeClient := fake.NewClientBuilder().
		WithScheme(mustNewScheme(t)).
		WithRuntimeObjects(objs...).
		WithStatusSubresource(&kyberv1.Agent{}).
		Build()
	srv := &api.Server{
		SecurityAudit: testutil.NewSecurityAudit(),
		K8sClient:     fakeClient,
		APIKey:        testAPIKey,
		Namespace:     "kyber-system",
		PublicURL:     publicURL,
		ValidRuntimes: map[string]bool{"claude-code": true},
		RuntimeImages: map[string]string{"claude-code": "test.invalid/claude-code:pinned"},
		TelegramMenu: &telegrammenu.Syncer{
			Client:    fakeClient,
			Namespace: "kyber-system",
			PublicURL: publicURL,
			Telegram:  telegrammenu.NewClient(bot.srv.URL),
		},
	}
	return &commsHarness{handler: srv.BuildHandler(), k8s: fakeClient}, bot
}

func callsOfType(calls []botAPICall, typ string) []int64 {
	var out []int64
	for _, c := range calls {
		if c.Type == typ {
			out = append(out, c.Chat)
		}
	}
	slices.Sort(out)
	return out
}

func consoleButtonStatus(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	button, ok := decodeChannel(t, rr)["consoleButton"].(map[string]any)
	if !ok {
		return ""
	}
	status, _ := button["status"].(string)
	return status
}

func TestConsoleButton_PutTelegram_SetsButtonAndReportsActive(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "https://kyber-test.example", commsAgent("dave"))

	rr := h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "123:abc", "allowedUserIds": []string{"1000000001", "1000000002"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rr.Code, rr.Body.String())
	}

	calls := bot.take()
	if got := callsOfType(calls, "web_app"); !slices.Equal(got, []int64{1000000001, 1000000002}) {
		t.Fatalf("button set for %v, want both allowed users", got)
	}
	for _, c := range calls {
		if c.Token != "123:abc" || c.URL != "https://kyber-test.example/agents/dave?from=telegram" {
			t.Errorf("call = %+v, want dave's bot and dave's console page", c)
		}
	}
	if got := consoleButtonStatus(t, rr); got != "active" {
		t.Errorf("consoleButton.status = %q, want active (body=%s)", got, rr.Body.String())
	}

	// GET agrees, and reading makes no Telegram call.
	rr = h.do(t, http.MethodGet, "/api/v1/agents/dave/comms/telegram", nil)
	if got := consoleButtonStatus(t, rr); got != "active" {
		t.Errorf("GET consoleButton.status = %q, want active", got)
	}
	if calls := bot.take(); len(calls) != 0 {
		t.Errorf("GET called Telegram: %+v", calls)
	}
}

func TestConsoleButton_PutTelegram_AllowlistChange_AddsAndRemoves(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "https://kyber-test.example", commsAgent("dave"))
	h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "123:abc", "allowedUserIds": []string{"1000000001", "1000000002"}})
	bot.take()

	// No botToken: the stored one is kept.
	rr := h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"allowedUserIds": []string{"1000000002", "1000000003"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	calls := bot.take()
	if got := callsOfType(calls, "web_app"); !slices.Equal(got, []int64{1000000003}) {
		t.Errorf("set for %v, want only the added user", got)
	}
	if got := callsOfType(calls, "default"); !slices.Equal(got, []int64{1000000001}) {
		t.Errorf("removed for %v, want only the user taken off the allowlist", got)
	}
}

func TestConsoleButton_PutTelegram_ReplacedBot_OldBotLosesButtonNewBotGainsIt(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "https://kyber-test.example", commsAgent("dave"))
	h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "111:old", "allowedUserIds": []string{"1000000001"}})
	bot.take()

	h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "222:new", "allowedUserIds": []string{"1000000001"}})
	calls := bot.take()
	if len(calls) != 2 {
		t.Fatalf("calls = %+v, want a removal on the old bot and a set on the new one", calls)
	}
	var sawOldRemoval, sawNewSet bool
	for _, c := range calls {
		sawOldRemoval = sawOldRemoval || (c.Token == "111:old" && c.Type == "default")
		sawNewSet = sawNewSet || (c.Token == "222:new" && c.Type == "web_app")
	}
	if !sawOldRemoval || !sawNewSet {
		t.Errorf("calls = %+v, want old bot reset and new bot set", calls)
	}
}

func TestConsoleButton_DeleteTelegram_RemovesButtonBeforeTheTokenIsDeleted(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "https://kyber-test.example", commsAgent("dave"))
	h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "123:abc", "allowedUserIds": []string{"1000000001"}})
	bot.take()

	if rr := h.do(t, http.MethodDelete, "/api/v1/agents/dave/comms/telegram", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("want 204, got %d: %s", rr.Code, rr.Body.String())
	}
	calls := bot.take()
	if len(calls) != 1 || calls[0].Type != "default" || calls[0].Chat != 1000000001 || calls[0].Token != "123:abc" {
		t.Fatalf("calls = %+v, want one removal for the allowed user with the stored token", calls)
	}
	if _, err := h.secret(t, "dave-telegram"); err == nil {
		t.Error("bot token should still be deleted with the channel")
	}
}

func TestConsoleButton_TelegramUnreachable_NeverFailsTheOperatorsRequest(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "https://kyber-test.example", commsAgent("dave"))
	bot.setDown(true)

	rr := h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "123:abc", "allowedUserIds": []string{"1000000001"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT with Telegram down: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := consoleButtonStatus(t, rr); got != "pending" {
		t.Errorf("consoleButton.status = %q, want pending", got)
	}
	if strings.Contains(rr.Body.String(), "123:abc") {
		t.Errorf("response leaked the bot token: %s", rr.Body.String())
	}

	if rr := h.do(t, http.MethodDelete, "/api/v1/agents/dave/comms/telegram", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("DELETE with Telegram down: want 204, got %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := h.secret(t, "dave-telegram"); err == nil {
		t.Error("bot token should be deleted even when the button could not be removed")
	}
}

func TestConsoleButton_NoPublicHTTPSAddress_SetsNothingAndSaysWhy(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "", commsAgent("dave"))

	rr := h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "123:abc", "allowedUserIds": []string{"1000000001"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if calls := bot.take(); len(calls) != 0 {
		t.Errorf("called Telegram with no page to open: %+v", calls)
	}
	button, _ := decodeChannel(t, rr)["consoleButton"].(map[string]any)
	if button["status"] != "unavailable" || button["detail"] == "" {
		t.Errorf("consoleButton = %v, want unavailable with a reason", button)
	}
}

func TestConsoleButton_AbsentWithoutABotAndOnOtherChannels(t *testing.T) {
	h, _ := buildConsoleButtonHarness(t, "https://kyber-test.example", commsAgent("dave"))

	rr := h.do(t, http.MethodGet, "/api/v1/agents/dave/comms", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "consoleButton") {
		t.Errorf("consoleButton reported for an agent with no bot: %s", rr.Body.String())
	}
}

func TestConsoleButton_NotConfigured_ServerStillWorks(t *testing.T) {
	// buildCommsHarness leaves TelegramMenu nil, as every pre-existing test does.
	h := buildCommsHarness(t, commsAgent("dave"))
	rr := h.do(t, http.MethodPut, "/api/v1/agents/dave/comms/telegram",
		map[string]any{"botToken": "123:abc", "allowedUserIds": []string{"1000000001"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "consoleButton") {
		t.Errorf("consoleButton reported without a syncer: %s", rr.Body.String())
	}
	if rr := h.do(t, http.MethodDelete, "/api/v1/agents/dave/comms/telegram", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("want 204, got %d", rr.Code)
	}
}

func TestConsoleButton_CreateAgentWithBot_SetsButton(t *testing.T) {
	h, bot := buildConsoleButtonHarness(t, "https://kyber-test.example", defaultMachine())

	body := `{"name":"dave","machine":"worker-1","runtime":"claude-code","model":"claude-sonnet-4",` +
		`"secrets":{"authType":"oauth","oauthToken":"test-oauth-token","telegramEnabled":true,` +
		`"telegramBotToken":"123:abc","telegramAllowedUserIds":["1000000001"]}}`
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testAPIKey)
	h.handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rr.Code, rr.Body.String())
	}

	calls := bot.take()
	if len(calls) != 1 || calls[0].Type != "web_app" || calls[0].Chat != 1000000001 ||
		calls[0].URL != "https://kyber-test.example/agents/dave?from=telegram" {
		t.Fatalf("calls = %+v, want the new agent's bot to get its console button", calls)
	}
	if err := h.k8s.Get(context.Background(), types.NamespacedName{Namespace: "kyber-system", Name: "dave"}, &kyberv1.Agent{}); err != nil {
		t.Fatalf("agent not created: %v", err)
	}
}
