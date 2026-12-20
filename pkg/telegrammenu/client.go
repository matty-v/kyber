// Package telegrammenu keeps the menu button on each agent's Telegram bot
// pointing at that agent's page in the Kyber console (MAT-236).
//
// The button is Telegram's per-chat "menu button": a labelled control beside
// the message box that opens a web page inside Telegram. Kyber sets it for
// each allowed user of an agent's bot, so one tap from the agent's chat opens
// the existing console at /agents/<name>. Sign-in, permissions and security
// history are the console's own; the button is only a link.
//
// This is the only place the control plane calls Telegram. Message traffic
// stays with the sidecar (cmd/kyber-mcp-telegram), which owns polling.
package telegrammenu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is Telegram's Bot API host.
const DefaultBaseURL = "https://api.telegram.org"

// DefaultTimeout bounds one Bot API call. A request handler makes at most a
// handful of these, so the value is also what an operator waits when Telegram
// is unreachable.
const DefaultTimeout = 5 * time.Second

// maxResponseBytes caps how much of a Bot API response is read. The answer to
// setChatMenuButton is a few dozen bytes.
const maxResponseBytes = 64 << 10

// APIError is a well-formed refusal from Telegram ({"ok":false,...}).
type APIError struct {
	Code        int
	Description string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram refused the request (%d): %s", e.Code, e.Description)
}

// Permanent reports whether retrying the same call later cannot succeed
// without something changing on Telegram's side. 400 and 403 are how Telegram
// answers for a chat that does not exist yet or a user who blocked the bot;
// 401 and 404 mean the token no longer belongs to a bot.
func (e *APIError) Permanent() bool {
	switch e.Code {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// Client calls the one Bot API method this package needs.
type Client struct {
	// BaseURL is the Bot API host. Empty means DefaultBaseURL.
	BaseURL string
	// HTTP is the client to use. Nil means a client with DefaultTimeout.
	HTTP *http.Client
}

// NewClient returns a Client for baseURL ("" for Telegram itself).
func NewClient(baseURL string) *Client {
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Timeout: DefaultTimeout}}
}

// SetWebApp makes the menu button in the bot's private chat with userID open
// pageURL inside Telegram, labelled text.
func (c *Client) SetWebApp(ctx context.Context, token, userID, text, pageURL string) error {
	return c.setChatMenuButton(ctx, token, userID, map[string]any{
		"type":    "web_app",
		"text":    text,
		"web_app": map[string]string{"url": pageURL},
	})
}

// Reset returns the menu button in the bot's private chat with userID to the
// bot's default.
func (c *Client) Reset(ctx context.Context, token, userID string) error {
	return c.setChatMenuButton(ctx, token, userID, map[string]any{"type": "default"})
}

func (c *Client) setChatMenuButton(ctx context.Context, token, userID string, button map[string]any) error {
	// A private chat's id is the user's id. Telegram wants it as a number.
	chatID, err := strconv.ParseInt(userID, 10, 64)
	if err != nil {
		return fmt.Errorf("parsing telegram user id: not a 64-bit integer")
	}
	body, err := json.Marshal(map[string]any{"chat_id": chatID, "menu_button": button})
	if err != nil {
		return fmt.Errorf("encoding setChatMenuButton request: %w", err)
	}

	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/bot"+token+"/setChatMenuButton", bytes.NewReader(body))
	if err != nil {
		// The error text would quote the URL, and the URL holds the token.
		return errors.New("building setChatMenuButton request")
	}
	req.Header.Set("Content-Type", "application/json")

	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DefaultTimeout}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("calling telegram setChatMenuButton: %w", withoutURL(err))
	}
	defer resp.Body.Close()

	var parsed struct {
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("reading telegram setChatMenuButton response: %w", err)
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("telegram setChatMenuButton returned HTTP %d with an unreadable body", resp.StatusCode)
	}
	if !parsed.OK {
		code := parsed.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &APIError{Code: code, Description: parsed.Description}
	}
	return nil
}

// withoutURL drops the request URL from a transport error. net/http wraps
// failures in *url.Error, whose text quotes the full URL — and a Bot API URL
// contains the bot token. The cause underneath (dial, TLS, timeout) does not.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}
