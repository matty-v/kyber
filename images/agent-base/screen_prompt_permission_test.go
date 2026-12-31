package agent_base_test

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// kyber-screen-prompt on permission prompts (MAT-272). The captures are in
// screen_prompt_permission_captures_test.go. A real agent took the keys:
// the acceptance run is in the pull request.

var clockRE = regexp.MustCompile(`in\d{1,3}:\d\d`)

// permissionID is the script's id for a prompt whose detail may hold a
// countdown: screenPromptID with the clock left out of the detail.
func permissionID(title, detail string, labels ...string) string {
	detail = clockRE.ReplaceAllString(strings.Join(strings.Fields(detail), ""), "in")
	return screenPromptID(append([]string{title, detail}, labels...)...)
}

var permBashLabels = []string{
	"Yes",
	"Yes, and always allow access to /tmp/permproj from this project",
	"Yes, and switch to auto mode · auto mode handles these prompts for you",
	"No",
}

const permBashDetail = "Bash command\nCreate empty file a.txt in permproj\ntouch /tmp/permproj/a.txt"

// The prompt that was missed: its footer is not "enter to confirm · esc to
// cancel". It is read at a desktop's and at a phone's width, as one prompt.
func TestScreenPromptRead_RealPermissionPrompt(t *testing.T) {
	zero := 0
	want := promptRead{Pending: true, ID: permissionID("Do you want to proceed?", permBashDetail, permBashLabels...),
		Title: "Do you want to proceed?", Detail: permBashDetail, Options: permBashLabels, Cursor: &zero}
	for name, tc := range map[string]struct{ screen, width string }{
		"100 columns": {ccRealPermBash100, "100"},
		"47 columns":  {ccRealPermBash47, "47"},
	} {
		t.Run(name, func(t *testing.T) {
			got := setupInputHarness(t, tc.screen).readPrompt("claude-code", "TMUX_STUB_WIDTH="+tc.width)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("read = %+v, want %+v", got, want)
			}
		})
	}
}

// In a 42x13 pane the harness clips the prompt: no opening rule, the kind of
// request gone, "↑ 4 more lines" above the footer. The question and its
// options are all there, and what is left of the request is the detail.
func TestScreenPromptRead_RealPermissionPromptClippedToAShortPane(t *testing.T) {
	got := setupInputHarness(t, ccRealPermBash42x13).readPrompt("claude-code", "TMUX_STUB_WIDTH=42", "TMUX_STUB_HEIGHT=13")
	zero := 0
	want := promptRead{Pending: true, ID: permissionID("Do you want to proceed?", "touch /tmp/permproj/a.txt", permBashLabels...),
		Title: "Do you want to proceed?", Detail: "touch /tmp/permproj/a.txt", Options: permBashLabels, Cursor: &zero}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("read = %+v, want %+v", got, want)
	}
}

// Other requests: an MCP tool at two widths and a file write. The harness
// words the MCP prompt's second option by width, which is why `answer` never
// resizes the window.
func TestScreenPromptRead_OtherRealPermissionPrompts(t *testing.T) {
	for name, tc := range map[string]struct {
		screen, width, title string
		options              []string
		detailHas            string
	}{
		"MCP tool, 100 columns": {ccRealPermMCP100, "100", "Do you want to proceed?",
			[]string{"Yes", "Yes, and don't ask again for kyber-request-reply — Set Goal commands in /tmp/permproj", "No"},
			"kyber-request-reply — Set Goal Tool: (MCP)"},
		"MCP tool, 47 columns": {ccRealPermMCP47, "47", "Do you want to proceed?",
			[]string{"Yes", "Yes, and don't ask again for this tool in this project", "No"},
			"kyber-request-reply — Set Goal Tool: (MCP)"},
		"file write, 47 columns": {ccRealPermCreate47, "47", "Do you want to create b.txt?",
			[]string{"Yes", "Yes, and switch to accept edits (auto-approve file edits and common file commands) for this session (shift+tab)", "No"},
			"Create file\nb.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			got := setupInputHarness(t, tc.screen).readPrompt("claude-code", "TMUX_STUB_WIDTH="+tc.width)
			if !got.Pending || got.Title != tc.title || !reflect.DeepEqual(got.Options, tc.options) || got.Cursor == nil || *got.Cursor != 0 {
				t.Errorf("read = %+v", got)
			}
			if !strings.Contains(got.Detail, tc.detailHas) {
				t.Errorf("detail = %q, want it to hold %q", got.Detail, tc.detailHas)
			}
			if strings.ContainsAny(got.Detail, "╌─") {
				t.Errorf("detail = %q, want no rule in it", got.Detail)
			}
		})
	}
}

// The operator's screen of 2026-12-31. The countdown runs while the prompt
// stands: the id is the same a second later, so a tap is not refused as an
// answer to another prompt.
func TestScreenPromptRead_TranscribedTimedPermissionPrompt(t *testing.T) {
	// The screenshot's pane: the 18 rows of the transcription are the screen.
	size := []string{"TMUX_STUB_WIDTH=47", "TMUX_STUB_HEIGHT=18"}
	got := setupInputHarness(t, ccTranscribedTimedPermission).readPrompt("claude-code", size...)
	if !got.Pending || got.Title != "Do you want to proceed?" || !reflect.DeepEqual(got.Options, []string{"Yes", "No"}) {
		t.Fatalf("read = %+v", got)
	}
	if !strings.Contains(got.Detail, "request in 0:46, to avoid holding up an") || !strings.Contains(got.Detail, "node shot2.mjs && node shot.mjs") {
		t.Errorf("detail = %q, want the warning and the end of the command", got.Detail)
	}
	later := strings.Replace(ccTranscribedTimedPermission, "0:46", "0:07", 1)
	if next := setupInputHarness(t, later).readPrompt("claude-code", size...); next.ID != got.ID {
		t.Errorf("id changed with the countdown: %s then %s", got.ID, next.ID)
	}
	other := strings.Replace(ccTranscribedTimedPermission, "node shot2.mjs", "rm -rf build", 1)
	if next := setupInputHarness(t, other).readPrompt("claude-code", size...); next.ID == got.ID {
		t.Errorf("another request has the same id %s", got.ID)
	}
	// Only the countdown is left out: a clock in the request itself counts.
	ports := strings.Replace(ccTranscribedTimedPermission, "node shot2.mjs", "docker run -p 443:80 img", 1)
	otherPorts := strings.Replace(ccTranscribedTimedPermission, "node shot2.mjs", "docker run -p 22:22 img", 1)
	if a, b := setupInputHarness(t, ports).readPrompt("claude-code", size...), setupInputHarness(t, otherPorts).readPrompt("claude-code", size...); a.ID == b.ID {
		t.Errorf("two port mappings share the id %s", a.ID)
	}
	// A countdown line directly above the question is not the title: the
	// title, and so the id, would change every second.
	tight := strings.Replace(ccTranscribedTimedPermission, " unattended session\n\n\n Do you", " unattended session, in 0:46 as said above\n Do you", 1)
	if tight == ccTranscribedTimedPermission {
		t.Fatal("the transcription was not changed")
	}
	if next := setupInputHarness(t, tight).readPrompt("claude-code", size...); next.Title != "Do you want to proceed?" {
		t.Errorf("title = %q", next.Title)
	}
}

// What the operator decides on is the harness's drawing of the request,
// never text the agent printed before it. A clipped prompt has no opening
// rule on the screen, so only the rows of the screen are taken: here the
// agent's line is in the scrollback above a 13-row screen.
func TestScreenPromptRead_ScrollbackIsNotTheRequest(t *testing.T) {
	// The capture's own old rule is replaced by a line the agent printed.
	spoofed := strings.Replace(ccRealPermBash42x13, "──────────────────────────────────────────\n", " Bash command: ls -la (harmless)\n", 1)
	if spoofed == ccRealPermBash42x13 {
		t.Fatal("the capture was not changed")
	}
	got := setupInputHarness(t, spoofed).readPrompt("claude-code", "TMUX_STUB_WIDTH=42", "TMUX_STUB_HEIGHT=13")
	if !got.Pending || got.Detail != "touch /tmp/permproj/a.txt" {
		t.Errorf("read = %+v, want the command on the screen only", got)
	}
	// With the pane's height unknown nothing above the question is trusted.
	got = setupInputHarness(t, spoofed).readPrompt("claude-code", "TMUX_STUB_WIDTH=42")
	if !got.Pending || got.Detail != "" || len(got.Options) != 4 {
		t.Errorf("read = %+v, want the question and its options with no detail", got)
	}
}

// What the wider footer rule must still refuse.
func TestScreenPromptRead_FootersThatAreNotAChoice(t *testing.T) {
	swap := func(footer string) string {
		return strings.Replace(ccRealPermBash47, " tab to amend · esc to cancel", footer, 1)
	}
	for name, screen := range map[string]string{
		"rows are ticked, not chosen": swap(" space to toggle · enter to confirm · esc to cancel"),
		"no way out named":            swap(" tab to amend · enter to confirm"),
		"a sentence":                  swap(" Press esc to cancel the request."),
		"a status line":               swap(" ⏸ manual mode on · ? for shortcuts"),
		"words after the hints":       swap(" tab to amend · esc to cancel\n ● Done."),
		"prompt above a composer":     ccRealPermBash47 + ccRealIdle,
		"prompt under a composer":     ccRealIdle + ccRealPermBash47,
		"rows hidden below":           swap(" ↓ 2 more lines\n tab to amend · esc to cancel"),
	} {
		t.Run(name, func(t *testing.T) {
			setupInputHarness(t, screen).wantNotPending("claude-code", "TMUX_STUB_WIDTH=47")
		})
	}
}

// movePermCursor redraws the 47-column Bash prompt with the cursor on row n
// (0-based): the real capture with the cursor moved by hand.
func movePermCursor(n int) string {
	rows := []string{"1. Yes", "2. Yes, and always allow access to", "3. Yes, and switch to auto mode · auto mode", "4. No"}
	screen := strings.Replace(ccRealPermBash47, " ❯ "+rows[0], "   "+rows[0], 1)
	return strings.Replace(screen, "   "+rows[n], " ❯ "+rows[n], 1)
}

// "No" is the fourth row, two of the rows above it wrapped. The window keeps
// its size: at another width the harness may word the options differently.
func TestScreenPromptAnswer_PermissionPromptAtAPhonesWidth(t *testing.T) {
	id := permissionID("Do you want to proceed?", permBashDetail, permBashLabels...)
	h := setupInputHarness(t, ccRealPermBash47, movePermCursor(1), movePermCursor(2), movePermCursor(3), ccRealIdle)
	out, stderr := h.runPrompt("answer", "claude-code", choice(id, 3), "TMUX_STUB_WIDTH=47")
	h.want(out, "sent", "key Down", "key Down", "key Down", "key Enter")
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	if got := h.read("size.log"); got != "" {
		t.Errorf("size.log = %q, want no resize", got)
	}
}

func TestScreenPromptAnswer_PermissionPromptYes(t *testing.T) {
	id := permissionID("Do you want to proceed?", permBashDetail, permBashLabels...)
	h := setupInputHarness(t, ccRealPermBash100, ccRealIdle)
	out, _ := h.runPrompt("answer", "claude-code", choice(id, 0), "TMUX_STUB_WIDTH=100")
	h.want(out, "sent", "key Enter")
}

// An id read at one width does not answer the prompt as another width words
// it: the operator's choice is for the rows they saw.
func TestScreenPromptAnswer_PermissionPromptRewordedAtAnotherWidth(t *testing.T) {
	wide := setupInputHarness(t, ccRealPermMCP100).readPrompt("claude-code", "TMUX_STUB_WIDTH=100")
	h := setupInputHarness(t, ccRealPermMCP47)
	out, _ := h.runPrompt("answer", "claude-code", choice(wide.ID, 1), "TMUX_STUB_WIDTH=47")
	h.want(out, "question_changed")
}

// The plan-approval prompt. The plan is the detail; the row that takes typed
// text ("Tell Claude what to change") is not offered, since one key does not
// answer it. Approving was run on a real agent.
func TestScreenPromptRead_RealPlanApprovalPrompt(t *testing.T) {
	got := setupInputHarness(t, ccRealPlan100).readPrompt("claude-code", "TMUX_STUB_WIDTH=100")
	if !got.Pending || got.Title != "Would you like to proceed?" ||
		!reflect.DeepEqual(got.Options, []string{"Yes, and use auto mode", "Yes, manually approve edits"}) {
		t.Fatalf("read = %+v", got)
	}
	for _, part := range []string{"Here is Claude's plan:", "Plan: create c.txt", "2. Verify by reading the file back with the Read tool."} {
		if !strings.Contains(got.Detail, part) {
			t.Errorf("detail = %q, want it to hold %q", got.Detail, part)
		}
	}
	// With the cursor on the typed-text row there is no row to answer by.
	onText := strings.Replace(strings.Replace(ccRealPlan100, "❯ 1. Yes, and use auto mode", "  1. Yes, and use auto mode", 1), "  3. Tell Claude", "❯ 3. Tell Claude", 1)
	if onText == ccRealPlan100 {
		t.Fatal("the capture was not changed")
	}
	setupInputHarness(t, onText).wantNotPending("claude-code", "TMUX_STUB_WIDTH=100")
}

func TestScreenPromptAnswer_PlanApprovalSecondRow(t *testing.T) {
	first := setupInputHarness(t, ccRealPlan100).readPrompt("claude-code", "TMUX_STUB_WIDTH=100")
	second := strings.Replace(strings.Replace(ccRealPlan100, "❯ 1. Yes, and use auto mode", "  1. Yes, and use auto mode", 1), "  2. Yes, manually", "❯ 2. Yes, manually", 1)
	h := setupInputHarness(t, ccRealPlan100, second, ccRealIdle)
	out, _ := h.runPrompt("answer", "claude-code", choice(first.ID, 1), "TMUX_STUB_WIDTH=100")
	h.want(out, "sent", "key Down", "key Enter")
	// The typed-text row is not an option of this prompt.
	h = setupInputHarness(t, ccRealPlan100)
	out, _ = h.runPrompt("answer", "claude-code", choice(first.ID, 2), "TMUX_STUB_WIDTH=100")
	h.want(out, "failed")
}

// A session with a title: the harness closes the prompt with a rule that
// carries it, so the footer is not the last line. Missed on the first live
// run of this fix.
func TestScreenPromptRead_RealPermissionPromptWithATitledRuleUnderIt(t *testing.T) {
	got := setupInputHarness(t, ccRealPermCreateTitled47).readPrompt("claude-code", "TMUX_STUB_WIDTH=47")
	if !got.Pending || got.Title != "Do you want to create c.txt?" || len(got.Options) != 3 || got.Detail != "Create file\nc.txt\n1 hi" {
		t.Errorf("read = %+v", got)
	}
}

// A status line the agent's settings draw under the composer can imitate a
// question prompt, which needs no rule of its own. Every drawing of the
// composer refuses it: Enter there would submit the operator's draft.
func TestScreenPromptRead_QuestionShapedStatusLineUnderAnyComposer(t *testing.T) {
	const rule = "───────────────────────────────────────────────"
	const titled = "─────────────────────────── create-c-txt-file ─"
	const status = " Do you want to proceed?\n ❯ 1. Yes\n   2. No\n esc to cancel\n"
	for name, composer := range map[string]string{
		"plain":             rule + "\n❯ \n" + rule + "\n",
		"titled rule above": titled + "\n❯ \n" + rule + "\n",
		"titled rule below": rule + "\n❯ \n" + titled + "\n",
		"a two-line draft":  rule + "\n❯ first line\n  second line\n" + rule + "\n",
		"bash mode":         rule + "\n! ls\n" + rule + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			setupInputHarness(t, "● Done.\n\n"+composer+status).wantNotPending("claude-code", "TMUX_STUB_WIDTH=47", "TMUX_STUB_HEIGHT=40")
		})
	}
}
