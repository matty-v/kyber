package agent_base_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// These tests run kyber-answer-question against a stub tmux that replays
// pane captures. The captures marked "real" are copied from panes of real
// agents (Claude Code 2.1.353, Codex 0.179.0, width 80); the ones marked
// "built" follow the same layout for states that were described but not
// captured. Nothing here proves a real TUI accepts the keys: that is the
// acceptance run on real agents.

// --- real captures -------------------------------------------------------------

const ccFruit = `────────────────────────────────────────────────────────────────────────────────
  Ask · Fruit
  Pick a fruit?
  ❯ 1. Apple
       Apple.
    2. Banana
       Banana.
    3. Cherry
       Cherry.
    4. Type something else
  ↑/↓ to navigate · enter to select · esc to cancel
`

const ccColourFocused = `  Ask · Colour
  Pick a colour?
    1. Red
       Red.
    2. Blue
       Blue.
  ❯ 3. Type something else
  ↑/↓ to navigate · enter to submit · esc to cancel
`

const ccPet = `  Ask  Pet   Drink   Submit
  Pick a pet?
  ❯ 1. Cat
       Cat.
    2. Dog
       Dog.
    3. Type something else
  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel
`

const ccSubmit = `  Ask  Pet ✔   Drink ✔   Submit
  Pet:    Dog
  Drink:  Tea
  ❯ 1. Submit answers
    2. Cancel
  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel
`

const ccToppings = `  Ask · Toppings
  Pick toppings?
  ❯ 1. [ ] Cheese
           Cheese.
    2. [ ] Ham
           Ham.
    3. [ ] Olives
           Olives.
    4. [ ] Type something else
       Submit
  ↑/↓ to navigate · space to toggle · esc to cancel
`

// Right after the digit of "Type something else" in a multiSelect dialog: the
// row is ticked and the cursor has NOT moved to it. (The descriptions here
// carry no full stop.)
const ccSaucesFreeTicked = `  Ask · Sauces
  Pick sauces?
  ❯ 1. [ ] Pesto
           Pesto
    2. [ ] Tomato
           Tomato
    3. [✔] Type something else
       Submit
  ↑/↓ to navigate · space to toggle · esc to cancel
`

const ccSurvey = `● How is Claude doing this session? (optional)
  1: Bad    2: Fine   3: Good   0: Dismiss
`

const ccIdle = `────────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle)
`

const cxMainNative = `? Native answer?
  • Yes
  • No
• Working (39s • esc to interrupt)
────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~
  ← for agents · ? for shortcuts
`

const cxFruit = `• Working (38s • esc to interrupt)
• Queued follow-up inputs
  Pick a fruit?
  › 1. Apple
    2. Banana
    3. Cherry
    4. Other
  enter submit   ^] skip   shift+→ main prompt
`

const cxColourPasted = `• Queued follow-up inputs
  Pick a colour?
    1. Red
    2. Blue
  › 3. /help !ls it's "teal" & 100%
       line two
  enter submit   ^] skip   shift+→ main prompt
`

const cxPet = `• Queued follow-up inputs
  1 of 2
  Pick a pet?
  › 1. Cat
    2. Dog
    3. Other
  enter submit   ^] skip   shift+→ main prompt   shift+← next question
`

const cxDrink = `↪ Re: Pick a pet?
  Dog
• Working (45s • esc to interrupt)
• Queued follow-up inputs
  Pick a drink?
  › 1. Tea
    2. Coffee
    3. Other
  enter submit   ^] skip   shift+→ main prompt
`

// --- built captures --------------------------------------------------------------

const ccColour = `  Ask · Colour
  Pick a colour?
  ❯ 1. Red
       Red.
    2. Blue
       Blue.
    3. Type something else
  ↑/↓ to navigate · enter to select · esc to cancel
`

const ccDrink = `  Ask  Pet ✔   Drink   Submit
  Pick a drink?
  ❯ 1. Tea
       Tea.
    2. Coffee
       Coffee.
    3. Type something else
  ↑/↓ to navigate · ←/→ to switch · enter to select · esc to cancel
`

// ccColourTyped is the colour dialog with text typed into the free row; the
// row and footer are the real "multi-line paste shows as" capture.
func ccColourTyped(rows string) string {
	return "  Ask · Colour\n  Pick a colour?\n    1. Red\n       Red.\n    2. Blue\n       Blue.\n" + rows +
		"  ↑/↓ to navigate · enter to submit · esc to cancel\n"
}

// A 40-column pane: the question wraps behind the "│ " prefix (as the real
// 80-column capture of a long question does) and the footer wraps too.
const ccNarrow = `  Ask · Toppings
  │ Pick toppings for the very long
  │ pizza order that we are placing
  │ today for the whole team?
  ❯ 1. Cheese
       Cheese.
    2. Ham with a label long enough
       to wrap
    3. Type something else
  ↑/↓ to navigate · enter to select ·
  esc to cancel
`

const narrowQuestion = "Pick toppings for the very long pizza order that we are placing today for the whole team?"

// toppings renders the multiSelect dialog: cursor is the row the cursor is on
// (0 = Submit), ticks one character per row ("1" ticked), free the text of
// the free row.
func toppings(cursor int, ticks, free string) string {
	var b strings.Builder
	b.WriteString("  Ask · Toppings\n  Pick toppings?\n")
	for n, label := range []string{"Cheese", "Ham", "Olives", free} {
		mark, box := " ", " "
		if cursor == n+1 {
			mark = "❯"
		}
		if ticks[n] == '1' {
			box = "✔"
		}
		fmt.Fprintf(&b, "  %s %d. [%s] %s\n", mark, n+1, box, label)
		if n < 3 {
			fmt.Fprintf(&b, "           %s.\n", label)
		}
	}
	if cursor == 0 {
		b.WriteString("  ❯    Submit\n  ↑/↓ to navigate · enter to confirm · esc to cancel\n")
	} else {
		b.WriteString("       Submit\n  ↑/↓ to navigate · space to toggle · esc to cancel\n")
	}
	return b.String()
}

const freeRow = "Type something else"

func cxMain(question string, labels ...string) string {
	out := "? " + question + "\n"
	for _, label := range labels {
		out += "  • " + label + "\n"
	}
	return out + strings.SplitN(cxMainNative, "\n", 4)[3]
}

const cxIdle = `────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~
  ← for agents · ? for shortcuts
`

// cxColour is the colour question's answer screen with these three rows.
func cxColour(rows string) string {
	return "• Queued follow-up inputs\n  Pick a colour?\n" + rows + "  enter submit   ^] skip   shift+→ main prompt\n"
}

const (
	cxColourAsked   = "  › 1. Red\n    2. Blue\n    3. Other\n"
	cxColourFocused = "    1. Red\n    2. Blue\n  › 3. Other\n"
)

// --- harness -------------------------------------------------------------------

const answerID = "toolu_01SyntheticAnswer"

type answerHarness struct {
	t       *testing.T
	stub    string // the stub tmux's state directory
	lockDir string
	home    string
	pathEnv string
}

// setupAnswerHarness writes a stub tmux that shows screens[n] after n keys or
// pastes have reached the pane, and logs what it was sent:
//
//	argv.log  every invocation's arguments
//	keys.log  "key <name>", "paste <bytes> <sha256>", "cancel"
//	paste.<n> the bytes of the paste that was event n
func setupAnswerHarness(t *testing.T, screens ...string) *answerHarness {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	root := t.TempDir()
	h := &answerHarness{t: t, stub: filepath.Join(root, "stub"), lockDir: filepath.Join(root, "lock"), home: filepath.Join(root, "home")}
	stubBin := filepath.Join(root, "stubbin")
	for _, d := range []string{h.stub, filepath.Join(h.stub, "screens"), h.lockDir, h.home, stubBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for n, screen := range screens {
		h.write(filepath.Join("screens", fmt.Sprintf("%d.txt", n)), screen)
	}
	h.write("step", "0")
	h.write("mode", "0")
	writeStub(t, filepath.Join(stubBin, "tmux"), `#!/bin/bash
S="`+h.stub+`"
{ printf 'tmux'; printf ' %s' "$@"; printf '\n'; } >> "$S/argv.log"
[ "$1" = "-u" ] || { echo "no -u" >> "$S/keys.log"; exit 1; }
shift
step="$(cat "$S/step")"
case "$1" in
    has-session)
        [ "${TMUX_STUB_MODE:-ok}" = "absent" ] && exit 1
        exit 0
        ;;
    display-message)
        [ "${TMUX_STUB_MODE:-ok}" = "absent" ] && exit 1
        [ -f "$S/pane-gone-at-$step" ] && exit 1
        if [ "$5" = '#{pane_height}' ]; then printf '%s\n' "${TMUX_STUB_HEIGHT:-0}"; exit 0; fi
        printf '%s %s %s %s %s %s\n' "%7" "${TMUX_STUB_WINDOWS:-1}" "${TMUX_STUB_PANES:-1}" "$(cat "$S/mode")" "${TMUX_STUB_WIDTH:-80}" "${TMUX_STUB_COMMAND:-claude}"
        exit 0
        ;;
    capture-pane)
        [ -f "$S/screens/$step.txt" ] && cat "$S/screens/$step.txt"
        exit 0
        ;;
    send-keys)
        if [ "$4" = "-X" ]; then
            echo "cancel" >> "$S/keys.log"
            [ "${TMUX_STUB_MODE:-ok}" = "mode-stuck" ] || echo 0 > "$S/mode"
            exit 0
        fi
        echo "key $4" >> "$S/keys.log"
        [ -f "$S/remove-on-key" ] && rm -rf "$(cat "$S/remove-on-key")"
        echo $((step + 1)) > "$S/step"
        exit 0
        ;;
    load-buffer)
        cat > "$S/buffer"
        exit 0
        ;;
    paste-buffer)
        [ "${TMUX_STUB_MODE:-ok}" = "paste-fail" ] && exit 1
        cp "$S/buffer" "$S/paste.$step"
        echo "paste $(wc -c < "$S/buffer" | tr -d ' ') $(sha256sum < "$S/buffer" | cut -d' ' -f1)" >> "$S/keys.log"
        rm -f "$S/buffer"
        echo $((step + 1)) > "$S/step"
        exit 0
        ;;
    delete-buffer)
        rm -f "$S/buffer"
        exit 0
        ;;
    show-options)
        [ -f "$S/window-size" ] && cat "$S/window-size"
        exit 0
        ;;
    resize-window)
        echo "resize $5x$7" >> "$S/size.log"
        exit 0
        ;;
    set-option)
        echo "auto" >> "$S/size.log"
        exit 0
        ;;
esac
exit 1
`)
	h.pathEnv = stubBin + ":" + os.Getenv("PATH")
	return h
}

func (h *answerHarness) write(name, data string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.stub, name), []byte(data), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *answerHarness) read(name string) string {
	b, err := os.ReadFile(filepath.Join(h.stub, name))
	if err != nil {
		return ""
	}
	return string(b)
}

// hookFile writes the file Claude Code's PreToolUse hook keeps while the
// question with this id is open.
func (h *answerHarness) hookFile(id string) *answerHarness {
	h.t.Helper()
	dir := filepath.Join(h.home, ".claude", "kyber-pending-question", "11111111-2222-3333-4444-555555555555")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(`{"toolUseId":"`+id+`"}`), 0o600); err != nil {
		h.t.Fatal(err)
	}
	return h
}

// run executes the answerer and returns its stdout and stderr.
func (h *answerHarness) run(runtime, stdin string, extraEnv ...string) (string, string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := filepath.Join(dispatchRepoRoot(h.t), "images/agent-base/scripts/kyber-answer-question")
	cmd := exec.CommandContext(ctx, script, runtime)
	command := "claude"
	if runtime == "codex" {
		command = "codex"
	}
	cmd.Env = append(os.Environ(),
		"PATH="+h.pathEnv,
		"HOME="+h.home,
		"KYBER_JOBS_LOCK_DIR="+h.lockDir,
		"KYBER_JOBS_TMUX_SESSION=agent",
		"KYBER_ANSWER_WAIT_SCALE=0.02",
		"TMUX_STUB_COMMAND="+command,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		h.t.Fatalf("run: %v (stderr %d bytes)", err, stderr.Len())
	}
	return stdout.String(), stderr.String()
}

// sent returns what reached the pane, in order, e.g. ["key 2", "paste 5 ab12…"].
func (h *answerHarness) sent() []string {
	out := []string{}
	for _, line := range strings.Split(strings.TrimSpace(h.read("keys.log")), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// keys is sent() with each paste reduced to "paste".
func (h *answerHarness) keys() []string {
	out := h.sent()
	for n, line := range out {
		if strings.HasPrefix(line, "paste ") {
			out[n] = "paste"
		}
	}
	return out
}

func (h *answerHarness) want(stdout, token string, keys ...string) {
	h.t.Helper()
	if stdout != token+"\n" {
		h.t.Errorf("stdout = %q, want %q", stdout, token+"\n")
	}
	if keys == nil {
		keys = []string{}
	}
	if got := h.keys(); !reflect.DeepEqual(got, keys) {
		h.t.Errorf("sent to the pane: %q, want %q", got, keys)
	}
}

type aq struct {
	Index       int            `json:"index"`
	Text        string         `json:"text"`
	Options     []string       `json:"options"`
	MultiSelect bool           `json:"multiSelect"`
	Answer      map[string]any `json:"answer"`
}

func answerRequest(t *testing.T, id string, questions ...aq) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"id": id, "questions": questions})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func pick(n int) map[string]any     { return map[string]any{"option": n} }
func typed(s string) map[string]any { return map[string]any{"text": s} }
func fruit(a map[string]any) aq {
	return aq{0, "Pick a fruit?", []string{"Apple", "Banana", "Cherry"}, false, a}
}
func colour(a map[string]any) aq { return aq{0, "Pick a colour?", []string{"Red", "Blue"}, false, a} }
func pet(a map[string]any) aq    { return aq{0, "Pick a pet?", []string{"Cat", "Dog"}, false, a} }
func drink(a map[string]any) aq  { return aq{1, "Pick a drink?", []string{"Tea", "Coffee"}, false, a} }
func toppingsQ(a map[string]any) aq {
	return aq{0, "Pick toppings?", []string{"Cheese", "Ham", "Olives"}, true, a}
}
func picks(o ...int) map[string]any          { return map[string]any{"options": o} }
func (h *answerHarness) pasted(n int) string { return h.read(fmt.Sprintf("paste.%d", n)) }

// --- Claude Code: the proven sequences -----------------------------------------

func TestAnswerClaude_SingleOption(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
	out, stderr := h.run("claude-code", answerRequest(t, answerID, fruit(pick(1))))
	h.want(out, "sent", "key 2")
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
}

func TestAnswerClaude_FreeText(t *testing.T) {
	h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourTyped("  ❯ 3. teal\n"), ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("teal"))))
	h.want(out, "sent", "key 3", "paste", "key Enter")
	if got := h.pasted(1); got != "teal" {
		t.Errorf("pasted %q, want %q", got, "teal")
	}
}

func TestAnswerClaude_MultiLineText(t *testing.T) {
	h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourTyped("  ❯ 3. line one\n       line two\n"), ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("line one\nline two"))))
	h.want(out, "sent", "key 3", "paste", "key Enter")
	if got := h.pasted(1); got != "line one\nline two" {
		t.Errorf("pasted %q", got)
	}
}

// Typed text that looks like numbered rows must not be read as rows.
func TestAnswerClaude_TextThatLooksLikeRows(t *testing.T) {
	shown := ccColourTyped("  ❯ 3. 1. first\n       2. second\n       4. fourth\n")
	h := setupAnswerHarness(t, ccColour, ccColourFocused, shown, ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("1. first\n2. second\n4. fourth"))))
	h.want(out, "sent", "key 3", "paste", "key Enter")
}

func TestAnswerClaude_TwoQuestions(t *testing.T) {
	h := setupAnswerHarness(t, ccPet, ccDrink, ccSubmit, ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, drink(pick(0)), pet(pick(1)))) // answered in index order
	h.want(out, "sent", "key 2", "key 1", "key 1")
}

func TestAnswerClaude_TwoQuestionsWithText(t *testing.T) {
	petTyped := strings.Replace(strings.Replace(ccPet, "  ❯ 1. Cat", "    1. Cat", 1), "    3. Type something else", "  ❯ 3. Axolotl", 1)
	petFocused := strings.Replace(petTyped, "Axolotl", freeRow, 1)
	h := setupAnswerHarness(t, ccPet, petFocused, petTyped, ccDrink, ccSubmit, ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, pet(typed("Axolotl")), drink(pick(1))))
	h.want(out, "sent", "key 3", "paste", "key Enter", "key 2", "key 1")
}

func TestAnswerClaude_MultiSelect(t *testing.T) {
	if got := toppings(1, "0000", freeRow); got != ccToppings {
		t.Fatalf("the built multiSelect screen differs from the real capture:\n%s", got)
	}
	t.Run("options and text", func(t *testing.T) {
		h := setupAnswerHarness(t,
			ccToppings,
			toppings(1, "1000", freeRow),
			toppings(1, "1001", freeRow), // the free row's digit ticks it; the cursor stays
			toppings(4, "1001", "extra olives"),
			toppings(0, "1001", "extra olives"),
			ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(map[string]any{"options": []int{0}, "text": "extra olives"})))
		h.want(out, "sent", "key 1", "key 4", "paste", "key Down", "key Enter")
		if got := h.pasted(2); got != "extra olives" {
			t.Errorf("pasted %q", got)
		}
	})
	t.Run("pre-ticked boxes: only the differences are toggled", func(t *testing.T) {
		h := setupAnswerHarness(t,
			toppings(2, "0100", freeRow),
			toppings(1, "1100", freeRow),
			toppings(2, "1000", freeRow),
			toppings(3, "1010", freeRow),
			toppings(4, "1010", freeRow),
			toppings(0, "1010", freeRow),
			ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(2, 0))))
		h.want(out, "sent", "key 1", "key 2", "key 3", "key Down", "key Down", "key Enter")
	})
	t.Run("already as wanted: no toggle, walk to Submit", func(t *testing.T) {
		h := setupAnswerHarness(t,
			toppings(3, "0100", freeRow),
			toppings(4, "0100", freeRow),
			toppings(0, "0100", freeRow),
			ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(1))))
		h.want(out, "sent", "key Down", "key Down", "key Enter")
	})
	t.Run("text only", func(t *testing.T) {
		h := setupAnswerHarness(t,
			ccToppings,
			toppings(1, "0001", freeRow),
			toppings(4, "0001", "anchovies"),
			toppings(0, "0001", "anchovies"),
			ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(typed("anchovies"))))
		h.want(out, "sent", "key 4", "paste", "key Down", "key Enter")
	})
	// The screens of a real agent, options and text: the capture taken right
	// after the free row's digit, and the layout captured after the paste.
	t.Run("real captures: options and text", func(t *testing.T) {
		sauces := func(cursor int, pesto, free, hint string) string {
			out := ccSaucesFreeTicked
			if cursor != 1 {
				out = strings.Replace(out, "  ❯ 1. [", "    1. [", 1)
			}
			out = strings.Replace(out, "1. [ ] Pesto", "1. ["+pesto+"] Pesto", 1)
			if free == "" {
				out = strings.Replace(out, "3. [✔] Type something else", "3. [ ] Type something else", 1)
			} else {
				out = strings.Replace(out, "Type something else", free, 1)
			}
			if cursor == 3 {
				out = strings.Replace(out, "    3. [", "  ❯ 3. [", 1)
			}
			if cursor == 0 {
				out = strings.Replace(out, "       Submit", "  ❯    Submit", 1)
			}
			return strings.Replace(out, "space to toggle", hint, 1)
		}
		if got := sauces(1, " ", freeRow, "space to toggle"); got != ccSaucesFreeTicked {
			t.Fatalf("the built screen differs from the real capture:\n%s", got)
		}
		q := aq{0, "Pick sauces?", []string{"Pesto", "Tomato"}, true, map[string]any{"options": []int{0}, "text": "extra olives"}}
		h := setupAnswerHarness(t,
			sauces(1, " ", "", "space to toggle"),
			sauces(1, "✔", "", "space to toggle"),
			sauces(1, "✔", freeRow, "space to toggle"),
			sauces(3, "✔", "extra olives", "enter to confirm"),
			sauces(0, "✔", "extra olives", "enter to confirm"),
			ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, q))
		h.want(out, "sent", "key 1", "key 3", "paste", "key Down", "key Enter")
		if got := h.pasted(2); got != "extra olives" {
			t.Errorf("pasted %q", got)
		}
	})
	t.Run("the free row's digit does not tick it: no paste", func(t *testing.T) {
		h := setupAnswerHarness(t, ccToppings, ccToppings).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(typed("anchovies"))))
		h.want(out, "partly_sent", "key 4")
	})
	t.Run("a toggle that does not show: stop before Enter", func(t *testing.T) {
		h := setupAnswerHarness(t, ccToppings, ccToppings).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(0))))
		h.want(out, "partly_sent", "key 1")
	})
	t.Run("the cursor never reaches Submit: no Enter", func(t *testing.T) {
		stuck := toppings(1, "1000", freeRow)
		h := setupAnswerHarness(t, ccToppings, stuck, stuck).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(0))))
		h.want(out, "partly_sent", "key 1", "key Down")
	})
	t.Run("text already typed into the free row: not a state to edit", func(t *testing.T) {
		h := setupAnswerHarness(t, toppings(1, "0001", "something typed")).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(0))))
		h.want(out, "not_on_screen")
	})
	t.Run("an unreadable checkbox", func(t *testing.T) {
		h := setupAnswerHarness(t, strings.Replace(ccToppings, "2. [ ] Ham", "2. [?] Ham", 1)).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(0))))
		h.want(out, "not_on_screen")
	})
}

func TestAnswerClaude_NarrowPane(t *testing.T) {
	h := setupAnswerHarness(t, ccNarrow, ccIdle).hookFile(answerID)
	q := aq{0, narrowQuestion, []string{"Cheese", "Ham with a label long enough to wrap"}, false, pick(1)}
	out, _ := h.run("claude-code", answerRequest(t, answerID, q), "TMUX_STUB_WIDTH=40")
	h.want(out, "sent", "key 2")
}

// --- Codex: the proven sequences -----------------------------------------------

func TestAnswerCodex_SingleOption(t *testing.T) {
	h := setupAnswerHarness(t, cxMain("Pick a fruit?", "Apple", "Banana", "Cherry"), cxFruit, cxIdle)
	out, stderr := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(1))))
	h.want(out, "sent", "key S-Left", "key 2")
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
}

func TestAnswerCodex_RealMainView(t *testing.T) {
	answerScreen := "• Queued follow-up inputs\n  Native answer?\n  › 1. Yes\n    2. No\n    3. Other\n  enter submit   ^] skip   shift+→ main prompt\n"
	h := setupAnswerHarness(t, cxMainNative, answerScreen, cxIdle)
	q := aq{0, "Native answer?", []string{"Yes", "No"}, false, pick(0)}
	out, _ := h.run("codex", answerRequest(t, "call_native", q), "TMUX_STUB_COMMAND=node")
	h.want(out, "sent", "key S-Left", "key 1")
}

func TestAnswerCodex_MultiLineText(t *testing.T) {
	const answer = "/help !ls it's \"teal\" & 100%\nline two"
	for name, focused := range map[string]string{"the row keeps its label": cxColourFocused, "the row is emptied": "    1. Red\n    2. Blue\n  › 3.\n"} {
		t.Run(name, func(t *testing.T) {
			// Main view, answer screen, free row focused, the real capture
			// after the paste, main view again.
			h := setupAnswerHarness(t, cxMain("Pick a colour?", "Red", "Blue"), cxColour(cxColourAsked), cxColour(focused), cxColourPasted, cxIdle)
			out, _ := h.run("codex", answerRequest(t, "call_colour", colour(typed(answer))))
			h.want(out, "sent", "key S-Left", "key 3", "paste", "key Enter")
			// The exact bytes, once: everything else compares length and hash.
			if got := h.pasted(2); got != answer {
				t.Errorf("pasted %q, want %q", got, answer)
			}
		})
	}
}

func TestAnswerCodex_TwoQuestions(t *testing.T) {
	main := cxMain("Pick a pet?", "Cat", "Dog")
	h := setupAnswerHarness(t, main, cxPet, cxDrink, cxIdle)
	out, _ := h.run("codex", answerRequest(t, "call_two", pet(pick(1)), drink(pick(0))))
	h.want(out, "sent", "key S-Left", "key 2", "key 1")
}

// The reader lists only what is still unanswered: the second of two.
func TestAnswerCodex_SecondQuestionOnly(t *testing.T) {
	h := setupAnswerHarness(t, cxDrink, cxIdle)
	out, _ := h.run("codex", answerRequest(t, "call_two", drink(pick(1))))
	h.want(out, "sent", "key 2") // the answer screen is already open: no Shift+Left
}

// Shift+Left only switches views: when the answer screen does not come up,
// nothing of the answer was sent, and Shift+Right is not sent to a screen
// that is not an answer screen.
func TestAnswerCodex_AnswerScreenDoesNotOpen(t *testing.T) {
	main := cxMain("Pick a fruit?", "Apple", "Banana", "Cherry")
	h := setupAnswerHarness(t, main, main, main)
	out, _ := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(1))))
	h.want(out, "not_on_screen", "key S-Left")
}

// The question scrolled out of the main view as the turn went on. The control
// plane has just read it as pending, so the answer screen is opened anyway.
func TestAnswerCodex_QuestionScrolledOutOfTheMainView(t *testing.T) {
	for name, main := range map[string]string{
		"working":             "• Ran a long command\n  └ plenty of output\n" + strings.SplitN(cxMainNative, "\n", 4)[3],
		"composer and footer": "• Ran a long command\n  └ plenty of output\n" + cxIdle,
	} {
		t.Run(name, func(t *testing.T) {
			h := setupAnswerHarness(t, main, cxFruit, cxIdle)
			out, _ := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(1))))
			h.want(out, "sent", "key S-Left", "key 2")
		})
	}
}

// The answer screen opened on a question that is not the one being answered:
// back to the main view, nothing else.
func TestAnswerCodex_AnswerScreenShowsAnotherQuestion(t *testing.T) {
	h := setupAnswerHarness(t, cxIdle, cxPet, cxIdle)
	out, _ := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(1))))
	h.want(out, "not_on_screen", "key S-Left", "key S-Right")
}

func TestAnswerCodex_NextQuestionIsNotTheExpectedOne(t *testing.T) {
	h := setupAnswerHarness(t, cxMain("Pick a pet?", "Cat", "Dog"), cxPet, cxFruit)
	out, _ := h.run("codex", answerRequest(t, "call_two", pet(pick(1)), drink(pick(0))))
	h.want(out, "partly_sent", "key S-Left", "key 2")
}

// "1 of 2" stands on its own line; the question under it may start with a digit.
func TestAnswerCodex_CounterBeforeAQuestionThatStartsWithADigit(t *testing.T) {
	screen := "• Queued follow-up inputs\n  1 of 2\n  3 or 4 replicas?\n  › 1. 3\n    2. 4\n    3. Other\n" +
		"  enter submit   ^] skip   shift+→ main prompt   shift+← next question\n"
	h := setupAnswerHarness(t, screen, cxIdle)
	out, _ := h.run("codex", answerRequest(t, "call_replicas", aq{0, "3 or 4 replicas?", []string{"3", "4"}, false, pick(1)}))
	h.want(out, "sent", "key 2")
	t.Run("a question that only looks like the counter's tail is another question", func(t *testing.T) {
		h := setupAnswerHarness(t, screen)
		out, _ := h.run("codex", answerRequest(t, "call_replicas", aq{0, "23 or 4 replicas?", []string{"3", "4"}, false, pick(1)}))
		h.want(out, "not_on_screen")
	})
}

// An option's description sits under its row, indented further than the row
// numbers (real captures: numbers in column 4, descriptions in column 7, or
// 11 with checkboxes). One that starts like a numbered row is still a
// description.
func TestAnswerClaude_DescriptionThatLooksLikeARow(t *testing.T) {
	screen := "  Ask · Order\n  Pick?\n  ❯ 1. A\n       2. is the second-best choice\n    2. B\n       3. Type something else\n" +
		"    3. Type something else\n  ↑/↓ to navigate · enter to select · esc to cancel\n"
	h := setupAnswerHarness(t, screen, ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, aq{0, "Pick?", []string{"A", "B"}, false, pick(1)}))
	h.want(out, "sent", "key 2")
	t.Run("multiSelect", func(t *testing.T) {
		screen := strings.Replace(ccToppings, "           Cheese.\n", "           2. [✔] Ham is not this row\n", 1)
		h := setupAnswerHarness(t, screen, toppings(1, "0100", freeRow), toppings(2, "0100", freeRow), toppings(3, "0100", freeRow),
			toppings(4, "0100", freeRow), toppings(0, "0100", freeRow), ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(1))))
		h.want(out, "sent", "key 2", "key Down", "key Down", "key Down", "key Down", "key Enter")
	})
}

// Enter follows a paste only when the free row shows the pasted text.
func TestAnswer_EnterOnlyWhenTheFreeRowShowsTheAnswer(t *testing.T) {
	const long = "a rather long answer that the row cannot show in full on one line"
	for _, tc := range []struct {
		name, answer, row string
		enter             bool
	}{
		{"the answer", "teal", "  ❯ 3. teal\n", true},
		{"other text", "teal", "  ❯ 3. line one\n       line two\n", false},
		{"other text that starts alike", "teal green", "  ❯ 3. teal blue\n", false},
		{"the answer after text that was already there", "teal", "  ❯ 3. old teal\n", false},
		{"an empty row", "teal", "  ❯ 3.\n", false},
		{"only the first line of several", "line one\nline two", "  ❯ 3. line one\n", true},
		{"another first line", "line one\nline two", "  ❯ 3. line two\n", false},
		{"a long answer cut short", long, "  ❯ 3. a rather long answer that the…\n", true},
		{"a long answer wrapped", long, "  ❯ 3. a rather long answer that the row\n       cannot show in full on one line\n", true},
		{"a long answer cut too short to tell", long, "  ❯ 3. a rather\n", false},
	} {
		t.Run("claude: "+tc.name, func(t *testing.T) {
			h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourTyped(tc.row), ccIdle).hookFile(answerID)
			out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed(tc.answer))))
			if tc.enter {
				h.want(out, "sent", "key 3", "paste", "key Enter")
			} else {
				h.want(out, "partly_sent", "key 3", "paste")
			}
		})
	}
	t.Run("codex: other text", func(t *testing.T) {
		h := setupAnswerHarness(t, cxColour(cxColourAsked), cxColour(cxColourFocused), cxColourPasted, cxIdle)
		out, _ := h.run("codex", answerRequest(t, "call_colour", colour(typed("teal"))))
		h.want(out, "partly_sent", "key 3", "paste")
	})
	t.Run("claude multiSelect: other text", func(t *testing.T) {
		h := setupAnswerHarness(t, ccToppings, toppings(1, "0001", freeRow), toppings(4, "0001", "pineapple"), ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(typed("anchovies"))))
		h.want(out, "partly_sent", "key 4", "paste")
	})
}

// --- refusals: nothing may be typed ----------------------------------------------

func TestAnswer_NothingTypedUnlessTheQuestionIsOnScreen(t *testing.T) {
	apple := fruit(pick(0))
	for _, tc := range []struct {
		name, runtime, screen string
		question              aq
	}{
		{"claude: the survey that takes digits", "claude-code", ccSurvey, apple},
		{"claude: idle prompt", "claude-code", ccIdle, apple},
		{"claude: another question", "claude-code", ccColour, apple},
		{"claude: an option label differs", "claude-code", ccFruit, aq{0, "Pick a fruit?", []string{"Apple", "Banana", "Mango"}, false, pick(2)}},
		{"claude: labels in another order", "claude-code", ccFruit, aq{0, "Pick a fruit?", []string{"Banana", "Apple", "Cherry"}, false, pick(0)}},
		{"claude: fewer options than rows", "claude-code", ccFruit, aq{0, "Pick a fruit?", []string{"Apple", "Banana"}, false, pick(0)}},
		{"claude: more options than rows", "claude-code", ccFruit, aq{0, "Pick a fruit?", []string{"Apple", "Banana", "Cherry", "Date"}, false, pick(0)}},
		{"claude: the question text differs", "claude-code", ccFruit, aq{0, "Pick a vegetable?", []string{"Apple", "Banana", "Cherry"}, false, pick(0)}},
		{"claude: no footer", "claude-code", strings.Replace(ccFruit, "esc to cancel", "", 1), apple},
		{"claude: multiSelect asked, single shown", "claude-code", ccFruit, aq{0, "Pick a fruit?", []string{"Apple", "Banana", "Cherry"}, true, picks(0)}},
		{"claude: the review screen instead of the question", "claude-code", ccSubmit, pet(pick(0))},
		{"claude: a Codex screen", "claude-code", cxFruit, apple},
		{"claude: blank pane", "claude-code", "", apple},
		// Old dialog text is not a dialog: a dialog is the last thing on the
		// screen. Trailing blank lines (a pane taller than its content) are.
		{"claude: dialog text over the idle prompt", "claude-code", ccFruit + ccIdle, apple},
		{"claude: dialog text over the survey", "claude-code", ccFruit + ccSurvey, apple},
		{"claude: dialog text over a blank line and the idle prompt", "claude-code", ccFruit + "\n" + ccIdle, apple},
		{"claude: dialog text over one more line", "claude-code", ccFruit + "  1: Bad\n", apple},
		{"claude: multiSelect dialog text over the idle prompt", "claude-code", ccToppings + ccIdle, toppingsQ(picks(0))},
		{"codex: answer screen for another question", "codex", cxPet, apple},
		{"codex: a label differs on the answer screen", "codex", cxFruit, aq{0, "Pick a fruit?", []string{"Apple", "Banana", "Mango"}, false, pick(0)}},
		{"codex: answer screen text over the composer", "codex", cxFruit + cxIdle, apple},
		{"codex: answer screen text over the working main view", "codex", cxFruit + cxMainNative, apple},
		{"codex: a Claude Code screen", "codex", ccFruit, apple},
		{"codex: an unknown screen", "codex", "  Update available! 0.179.0 -> 0.180.0\n  1. Update now\n  2. Skip\n  Press enter to continue\n", apple},
		{"codex: a shell prompt", "codex", "kyber@agent:~$ \n", apple},
		{"codex: blank pane", "codex", "", apple},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := setupAnswerHarness(t, tc.screen).hookFile(answerID)
			out, _ := h.run(tc.runtime, answerRequest(t, answerID, tc.question))
			h.want(out, "not_on_screen")
		})
	}
	t.Run("claude: trailing blank lines under the dialog are fine", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit+"\n   \n\n", ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, apple))
		h.want(out, "sent", "key 1")
	})
	// Codex's ordinary view: Shift+Left is tried once (it only switches
	// views); when the answer screen does not then show the question,
	// nothing else is sent.
	for name, screen := range map[string]string{
		"codex: idle": cxIdle,
		"codex: main view shows another question":         cxMainNative,
		"codex: the question only in old transcript text": "  Pick a fruit?\n    1. Apple\n    2. Banana\n    3. Cherry\n    4. Other\n" + cxIdle,
	} {
		t.Run(name, func(t *testing.T) {
			h := setupAnswerHarness(t, screen, screen)
			out, _ := h.run("codex", answerRequest(t, "call_fruit", apple))
			h.want(out, "not_on_screen", "key S-Left")
		})
	}
}

// Once a key that changes the dialog has gone out, a run that stops is
// reported as partly_sent, whatever stopped it, and sends nothing more.
func TestAnswer_QuestionDisappearsBetweenKeyGroups(t *testing.T) {
	t.Run("claude: second question gone", func(t *testing.T) {
		h := setupAnswerHarness(t, ccPet, ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, pet(pick(1)), drink(pick(0))))
		h.want(out, "partly_sent", "key 2")
	})
	t.Run("claude: dialog gone before the paste", func(t *testing.T) {
		h := setupAnswerHarness(t, ccColour, ccSurvey).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("teal"))))
		h.want(out, "partly_sent", "key 3")
	})
	t.Run("claude: paste did not land, no Enter", func(t *testing.T) {
		h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourFocused).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("teal"))))
		h.want(out, "partly_sent", "key 3", "paste")
	})
	t.Run("claude: the review screen never comes", func(t *testing.T) {
		h := setupAnswerHarness(t, ccPet, ccDrink, ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, pet(pick(1)), drink(pick(0))))
		h.want(out, "partly_sent", "key 2", "key 1")
	})
	t.Run("codex: first of two delivered, the second never shows", func(t *testing.T) {
		h := setupAnswerHarness(t, cxPet, cxIdle)
		out, _ := h.run("codex", answerRequest(t, "call_two", pet(pick(1)), drink(pick(0))))
		h.want(out, "partly_sent", "key 2")
	})
	t.Run("codex: first of two delivered, the second's paste does not land", func(t *testing.T) {
		drinkFocused := strings.Replace(strings.Replace(cxDrink, "  › 1. Tea", "    1. Tea", 1), "    3. Other", "  › 3. Other", 1)
		h := setupAnswerHarness(t, cxPet, cxDrink, drinkFocused, drinkFocused)
		out, _ := h.run("codex", answerRequest(t, "call_two", pet(pick(1)), drink(typed("mate"))))
		h.want(out, "partly_sent", "key 2", "key 3", "paste")
	})
	t.Run("claude multiSelect: one box toggled, then the dialog goes", func(t *testing.T) {
		h := setupAnswerHarness(t, ccToppings, toppings(1, "1000", freeRow), ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(0, 2))))
		h.want(out, "partly_sent", "key 1", "key 3")
	})
	t.Run("claude multiSelect: toggled, then the hook file goes", func(t *testing.T) {
		h := setupAnswerHarness(t, ccToppings, toppings(1, "1000", freeRow), ccIdle).hookFile(answerID)
		h.write("remove-on-key", filepath.Join(h.home, ".claude", "kyber-pending-question"))
		out, _ := h.run("claude-code", answerRequest(t, answerID, toppingsQ(picks(0, 2))))
		h.want(out, "partly_sent", "key 1")
	})
	t.Run("codex: only Shift+Left went out: nothing of the answer was sent", func(t *testing.T) {
		h := setupAnswerHarness(t, cxIdle, cxIdle)
		out, _ := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(0))))
		h.want(out, "not_on_screen", "key S-Left")
	})
	t.Run("claude: the hook file goes mid-sequence", func(t *testing.T) {
		h := setupAnswerHarness(t, ccPet, ccDrink, ccSubmit, ccIdle).hookFile(answerID)
		// The stub removes the hook's file when the first key arrives, the
		// way the hook does once the call is answered in the terminal.
		h.write("remove-on-key", filepath.Join(h.home, ".claude", "kyber-pending-question"))
		out, _ := h.run("claude-code", answerRequest(t, answerID, pet(pick(1)), drink(pick(0))))
		h.want(out, "partly_sent", "key 2")
	})
	t.Run("the pane goes away (a restart)", func(t *testing.T) {
		h := setupAnswerHarness(t, ccPet, ccDrink, ccSubmit, ccIdle).hookFile(answerID)
		h.write("pane-gone-at-1", "")
		out, _ := h.run("claude-code", answerRequest(t, answerID, pet(pick(1)), drink(pick(0))))
		h.want(out, "partly_sent", "key 2")
	})
	t.Run("the paste fails", func(t *testing.T) {
		h := setupAnswerHarness(t, ccColour, ccColourFocused).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("teal"))), "TMUX_STUB_MODE=paste-fail")
		h.want(out, "partly_sent", "key 3")
		if _, err := os.Stat(filepath.Join(h.stub, "buffer")); !os.IsNotExist(err) {
			t.Error("the paste buffer was left behind")
		}
	})
}

func TestAnswer_CopyMode(t *testing.T) {
	t.Run("cancelled, then answered", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
		h.write("mode", "1")
		out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(2))))
		h.want(out, "sent", "cancel", "key 3")
	})
	t.Run("still in a mode after the cancel: refuse", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
		h.write("mode", "1")
		out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(2))), "TMUX_STUB_MODE=mode-stuck")
		h.want(out, "not_on_screen", "cancel")
	})
}

func TestAnswer_PaneMustBeTheHarnessAlone(t *testing.T) {
	for name, env := range map[string]string{
		"two panes":             "TMUX_STUB_PANES=2",
		"two windows":           "TMUX_STUB_WINDOWS=2",
		"a shell in the pane":   "TMUX_STUB_COMMAND=bash",
		"another harness there": "TMUX_STUB_COMMAND=codex",
	} {
		t.Run(name, func(t *testing.T) {
			h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
			out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))), env)
			h.want(out, "not_on_screen")
		})
	}
	t.Run("the allowlist can be set per pod", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))), "TMUX_STUB_COMMAND=claude-next", "KYBER_ANSWER_HARNESS_COMMANDS=claude, claude-next")
		h.want(out, "sent", "key 1")
	})
	t.Run("codex: the native binary's name", func(t *testing.T) {
		h := setupAnswerHarness(t, cxFruit, cxIdle)
		out, _ := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(0))), "TMUX_STUB_COMMAND=codex-x86_64-unknown-linux-musl")
		h.want(out, "sent", "key 1")
	})
}

// Every capture, key and paste goes to the pane id resolved at the start.
func TestAnswer_TargetsTheResolvedPane(t *testing.T) {
	h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourTyped("  ❯ 3. teal\n"), ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("teal"))))
	h.want(out, "sent", "key 3", "paste", "key Enter")
	resolved := false
	for _, line := range strings.Split(strings.TrimSpace(h.read("argv.log")), "\n") {
		if !strings.HasPrefix(line, "tmux -u ") {
			t.Errorf("tmux run without -u: %q", line)
		}
		switch {
		case strings.Contains(line, " has-session -t =agent"), strings.Contains(line, " delete-buffer "), strings.Contains(line, " load-buffer "):
		case strings.Contains(line, " -t =agent: "):
			if resolved {
				t.Errorf("the session was resolved a second time: %q", line)
			}
			resolved = true
		case !strings.Contains(line, " -t %7"):
			t.Errorf("not aimed at the resolved pane: %q", line)
		}
	}
	if !resolved {
		t.Error("the pane was never resolved from =agent:")
	}
	if !strings.Contains(h.read("argv.log"), "paste-buffer -p -d -b kyber-answer-") {
		t.Errorf("expected a bracketed paste from a buffer of the answerer's own: %s", h.read("argv.log"))
	}
}

func TestAnswerClaude_HookFileMissing(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile("toolu_another")
	out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))))
	h.want(out, "question_changed")
}

func TestAnswer_InputLockHeld(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
	holdLock(t, filepath.Join(h.lockDir, "tmux-input.lock"))
	out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))))
	h.want(out, "busy")
	if h.read("argv.log") != "" {
		t.Errorf("tmux was run while the input lock was held: %s", h.read("argv.log"))
	}
}

func TestAnswer_SessionLockHeld(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
	holdLock(t, filepath.Join(h.lockDir, "session.lock"))
	out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))))
	h.want(out, "session_restart_in_progress")
}

// A session.lock nobody holds (every pod that has restarted once) is fine,
// and the input lock is released when the run ends.
func TestAnswer_LocksAfterTheRun(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
	if err := os.WriteFile(filepath.Join(h.lockDir, "session.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))))
	h.want(out, "sent", "key 1")
	for _, name := range []string{"tmux-input.lock", "session.lock"} {
		if err := exec.Command("flock", "-n", filepath.Join(h.lockDir, name), "true").Run(); err != nil {
			t.Errorf("%s is still held after the run: %v", name, err)
		}
	}
}

func TestAnswer_LockDirectoryUnusable(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
	blocker := filepath.Join(h.lockDir, "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))), "KYBER_JOBS_LOCK_DIR="+filepath.Join(blocker, "sub"))
	h.want(out, "failed")
}

func TestAnswer_SessionAbsent(t *testing.T) {
	h := setupAnswerHarness(t, ccFruit).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(0))), "TMUX_STUB_MODE=absent")
	h.want(out, "agent_session_absent")
}

func TestAnswer_Unsupported(t *testing.T) {
	nine := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
	for _, tc := range []struct {
		name, runtime string
		questions     []aq
	}{
		{"more than 8 options", "claude-code", []aq{{0, "Pick?", nine, false, pick(0)}}},
		{"a question with no options", "codex", []aq{{0, "Say?", []string{}, false, typed("words")}}},
		{"multiSelect on Codex", "codex", []aq{{0, "Pick toppings?", []string{"Cheese", "Ham"}, true, picks(0)}}},
		{"multiSelect among several questions", "claude-code", []aq{pet(pick(0)), {1, "Pick toppings?", []string{"Cheese", "Ham"}, true, picks(0)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := setupAnswerHarness(t, ccFruit).hookFile(answerID)
			out, _ := h.run(tc.runtime, answerRequest(t, answerID, tc.questions...))
			h.want(out, "unsupported")
			if h.read("argv.log") != "" {
				t.Error("tmux was run for an unsupported answer")
			}
		})
	}
}

func TestAnswer_MalformedRequest(t *testing.T) {
	q := func(a map[string]any) string { return answerRequest(t, answerID, fruit(a)) }
	for name, stdin := range map[string]string{
		"not JSON":                        "pick the second one",
		"empty":                           "",
		"no questions":                    `{"id":"` + answerID + `","questions":[]}`,
		"an id that is a path":            answerRequest(t, "../../etc/passwd", fruit(pick(0))),
		"option out of range":             q(pick(3)),
		"option negative":                 q(pick(-1)),
		"option and text":                 q(map[string]any{"option": 0, "text": "x"}),
		"no answer":                       q(map[string]any{}),
		"options on a single-select":      q(picks(0)),
		"blank text":                      q(typed(" \n ")),
		"an unknown answer field":         q(map[string]any{"option": 0, "keys": "C-c"}),
		"multiSelect with nothing":        answerRequest(t, answerID, toppingsQ(picks())),
		"multiSelect with option":         answerRequest(t, answerID, toppingsQ(pick(0))),
		"multiSelect option repeated":     answerRequest(t, answerID, toppingsQ(picks(0, 0))),
		"multiSelect option out of range": answerRequest(t, answerID, toppingsQ(picks(3))),
		"two questions with one index":    answerRequest(t, answerID, pet(pick(0)), pet(pick(1))),
	} {
		t.Run(name, func(t *testing.T) {
			h := setupAnswerHarness(t, ccFruit).hookFile(answerID)
			out, _ := h.run("claude-code", stdin)
			h.want(out, "failed")
			if h.read("argv.log") != "" {
				t.Error("tmux was run for a malformed request")
			}
		})
	}
	t.Run("unknown runtime", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit).hookFile(answerID)
		out, _ := h.run("hermes", q(pick(0)))
		h.want(out, "failed")
	})
}

// Control characters never reach the pane: ESC could end the bracketed paste
// early and turn the rest of the text into keys.
func TestAnswer_ControlCharactersAreNotPasted(t *testing.T) {
	h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourTyped("  ❯ 3. teal[201~ and more\n"), ccIdle).hookFile(answerID)
	out, _ := h.run("claude-code", answerRequest(t, answerID, colour(typed("teal\x1b[201~\r\n\x03and\tmore\x00"))))
	h.want(out, "sent", "key 3", "paste", "key Enter")
	if got := h.pasted(1); got != "teal[201~\nand\tmore" {
		t.Errorf("pasted %q", got)
	}
}

// answerCanary stands in for prompt-derived text: the answer and the question.
const answerCanary = "SYNTHETIC-ANSWER-TEXT-must-never-escape"

func TestAnswer_TextStaysOutOfArgvStdoutAndStderr(t *testing.T) {
	check := func(t *testing.T, h *answerHarness, out, stderr string) {
		t.Helper()
		if stderr != "" {
			t.Errorf("stderr = %q, want nothing", stderr)
		}
		for where, content := range map[string]string{"stdout": out, "stderr": stderr, "tmux argv": h.read("argv.log"), "key log": h.read("keys.log")} {
			if strings.Contains(content, answerCanary) || strings.Contains(content, "Pick a") {
				t.Errorf("prompt-derived text in %s: %q", where, content)
			}
		}
		entries, err := os.ReadDir(h.lockDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if b, _ := os.ReadFile(filepath.Join(h.lockDir, entry.Name())); len(b) != 0 {
				t.Errorf("%s has content", entry.Name())
			}
		}
	}
	t.Run("claude: sent", func(t *testing.T) {
		h := setupAnswerHarness(t, ccColour, ccColourFocused, ccColourTyped("  ❯ 3. "+answerCanary+"\n"), ccIdle).hookFile(answerID)
		out, stderr := h.run("claude-code", answerRequest(t, answerID, colour(typed(answerCanary))))
		h.want(out, "sent", "key 3", "paste", "key Enter")
		check(t, h, out, stderr)
		if got := h.pasted(1); got != answerCanary {
			t.Errorf("the text did not reach the paste buffer: %q", got)
		}
	})
	t.Run("codex: sent", func(t *testing.T) {
		h := setupAnswerHarness(t, cxColour(cxColourAsked), cxColour(cxColourFocused), cxColour("    1. Red\n    2. Blue\n  › 3. "+answerCanary+"\n"), cxIdle)
		out, stderr := h.run("codex", answerRequest(t, "call_colour", colour(typed(answerCanary))))
		h.want(out, "sent", "key 3", "paste", "key Enter")
		check(t, h, out, stderr)
	})
	t.Run("refused", func(t *testing.T) {
		h := setupAnswerHarness(t, ccSurvey).hookFile(answerID)
		out, stderr := h.run("claude-code", answerRequest(t, answerID, aq{0, answerCanary + "?", []string{answerCanary}, false, typed(answerCanary)}))
		h.want(out, "not_on_screen")
		check(t, h, out, stderr)
	})
	t.Run("malformed", func(t *testing.T) {
		h := setupAnswerHarness(t, ccSurvey).hookFile(answerID)
		out, stderr := h.run("claude-code", `{"id": "`+answerCanary+`", "questions": "`+answerCanary+`"`)
		h.want(out, "failed")
		check(t, h, out, stderr)
	})
}

// holdLock flocks path from another process until the test ends.
func holdLock(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	holder := exec.CommandContext(ctx, "flock", path, "sleep", "10")
	if err := holder.Start(); err != nil {
		cancel()
		t.Fatalf("start lock holder: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = holder.Process.Kill()
		_ = holder.Wait()
	})
	waitForLockHeld(t, path)
}

// A phone-sized terminal peek leaves the window too small for the harness to
// draw the whole dialog (seen on a real agent: 42x13, "+2 more options"), so
// the answerer gives the window a fixed size for the run and hands it back.
func TestAnswer_WindowIsWidenedForTheRunAndHandedBack(t *testing.T) {
	t.Run("answered", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(1))))
		h.want(out, "sent", "key 2")
		if got := h.read("size.log"); got != "resize 120x50\nauto\n" {
			t.Errorf("size.log = %q, want a resize then automatic sizing", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		h := setupAnswerHarness(t, ccSurvey).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(1))))
		h.want(out, "not_on_screen")
		if got := h.read("size.log"); got != "resize 120x50\nauto\n" {
			t.Errorf("size.log = %q, want automatic sizing restored after a refusal", got)
		}
	})
	t.Run("stopped part way", func(t *testing.T) {
		h := setupAnswerHarness(t, ccPet, ccIdle).hookFile(answerID)
		out, _ := h.run("claude-code", answerRequest(t, answerID, pet(pick(1)), drink(pick(0))))
		h.want(out, "partly_sent", "key 2")
		if got := h.read("size.log"); got != "resize 120x50\nauto\n" {
			t.Errorf("size.log = %q, want automatic sizing restored", got)
		}
	})
	t.Run("a window with its own size setting keeps it", func(t *testing.T) {
		h := setupAnswerHarness(t, ccFruit, ccIdle).hookFile(answerID)
		h.write("window-size", "window-size manual\n")
		out, _ := h.run("claude-code", answerRequest(t, answerID, fruit(pick(1))))
		h.want(out, "sent", "key 2")
		if got := h.read("size.log"); got != "resize 120x50\n" {
			t.Errorf("size.log = %q, want no change to the window's own setting", got)
		}
	})
}

// cxMainQueued is Codex's ordinary view while a question waits, captured in
// full from a real Codex 0.179.0 agent: the view itself shows the "Queued
// follow-up inputs" line (with "? 1 question" and "shift+← to answer"), so
// that line alone must not be read as the answer screen being open.
const cxMainQueued = `    ▸ Called kyber_request_reply.set_goal
? Pick a fruit?
  • Apple
  • Banana
  • Cherry
• Working (40s • esc to interrupt)
• Queued follow-up inputs
  ? 1 question
    shift+← to answer
────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~ · Ask fruit preference
  ← for agents · ? for shortcuts
`

func TestAnswerCodex_RealMainViewShowsTheQueuedLine(t *testing.T) {
	answerScreen := "• Working (38s • esc to interrupt)\n• Queued follow-up inputs\n  Pick a fruit?\n  › 1. Apple\n    2. Banana\n    3. Cherry\n    4. Other\n  enter submit   ^] skip   shift+→ main prompt\n"
	h := setupAnswerHarness(t, cxMainQueued, answerScreen, cxIdle)
	out, _ := h.run("codex", answerRequest(t, "call_fruit", fruit(pick(1))), "TMUX_STUB_COMMAND=codex")
	h.want(out, "sent", "key S-Left", "key 2")
}
