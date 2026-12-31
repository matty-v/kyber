package agent_base_test

// Pane captures for kyber-screen-prompt.

// REAL capture (tmux capture-pane -p; Claude Code 2.1.353, 2026-12-30, a
// 100-column pane): the folder-trust prompt, the whole screen byte for byte,
// its blank lines included. Do not reflow or trim it.
const ccRealTrust = `
────────────────────────────────────────────────────────────────────────────────────────────────────
 Trust this folder?

 /tmp/newproj

 Files here can run code without asking. Learn more

 ❯ No, exit
   Yes, I trust this folder

 enter to confirm · esc to cancel




























`

// REAL, verbatim (tmux capture-pane -p -S -40 on a real agent): Claude Code
// 2.1.353's folder-trust prompt in a 42x13 pane. The harness draws it with no
// blank lines; "Learn more" is the harness's own wrap; the upper rule is an
// older one left in the scrollback.
const ccRealTrustShort = `
──────────────────────────────────────────

──────────────────────────────────────────
 Trust this folder?
 /tmp/newproj2
 Files here can run code without asking.
 Learn more
 ❯ No, exit
   Yes, I trust this folder
 enter to confirm · esc to cancel




`

// TRANSCRIBED, not captured: Claude Code 2.1.353's resume prompt, typed out
// from a phone screenshot of a narrow pane (lines wrapped by the harness).
// The words and the layout are the screenshot's; the exact indentation, the
// rule's length and the line breaks are a transcription and prove nothing
// byte for byte.
const ccTranscribedResume = `────────────────────────────────────────────
 This session is 1d 22h old and 346.1k tokens.

 Resuming the full session uses a lot of your
 usage limits. Resuming from a summary uses
 less.

 ❯ 1. Resume from summary (instant,
      recommended)
   2. Resume full session as-is
   3. Don't ask again

 enter to confirm · esc to cancel
`

// BUILT: the folder-trust prompt re-wrapped by hand to 42 columns with its
// blank lines kept, as a pane that narrow but tall enough might show it (not
// captured; the real 42x13 drawing is ccRealTrustShort).
const ccBuiltTrustNarrow = `──────────────────────────────────────────
 Trust this folder?

 /tmp/newproj

 Files here can run code without asking.
 Learn more

 ❯ No, exit
   Yes, I trust this folder

 enter to confirm · esc to cancel
`

// BUILT, not captured: a conversation above a prompt. A rendered markdown
// rule, the operator's message row ("❯ …") and more of the conversation under
// it: a rule and a "❯" row that are NOT a composer (no closing rule directly
// under the row).
const ccBuiltTranscriptAbove = `● Here is the summary.

────────────────────────────────────────────────────────────────────────────────────────────────────
❯ Thanks. Now restart in the new folder.

● Restarting.

`

// BUILT, not captured: the real idle composer with a status line under it
// that draws a look-alike of the prompt (its own rule, a heading, option
// rows, the footer). The keyboard is the composer's: Enter here would submit
// whatever is in it.
const ccBuiltStatusLineImitation = `● Done.

────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
 Trust this folder?

 ❯ 1. Yes, I trust this folder
   2. No, exit

 enter to confirm · esc to cancel
`
