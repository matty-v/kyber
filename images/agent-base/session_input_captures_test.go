package agent_base_test

// Real pane captures for kyber-session-input (tmux capture-pane -p; Claude
// Code 2.1.353 and Codex 0.179.0, 2026-12-30, 120x50 unless said to be
// 42x13): the last nine lines of each screen, byte for byte. Do not reflow
// or trim them; some lines end in a space or a no-break space.

// Claude Code: idle after an interrupt.
const ccRealIdle = `  the continent. The new design had an important advantage: it could be adjusted to face the prevailing wind, allowing
  it to catch more energy in areas where the breeze came mainly from one direction.
  The first European mills were commonly post mills.
∷ Interrupted · What should Claude do instead?
  control this session from your phone · /remot… · ✘ Auto-update failed: no write permission to npm prefix · Run clau…
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle)
`

// Claude Code: a turn running.
const ccRealWorking = `  survive as small instruments marked with divisions. The sundial was simple and accurate in its own terms, but it had
  obvious limits. It worked only in sunlight, its markings shifted with the seasons, and it told time only in a rough
  sense, without measuring the hours at night.
  Water clocks, or clepsydras, extended the measurement of time beyond the day. The basic principle was that water
                                           ✘ Auto-update failed: no write permission to npm prefix · Run claude doctor
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt
`

// Claude Code: a turn running with two queued messages: they render above the composer, which shows a placeholder.
const ccRealWorkingQueued = `  By the fourteenth century, clocks with dials were appearing, and the idea of showing the hours visually spread across
❯ Later, say PLUM.
❯ And then say PEAR.
  ⎿  Queued · ctrl+x ctrl+s to send now
                                           ✘ Auto-update failed: no write permission to npm prefix · Run claude doctor
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ Press up to edit queued messages
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt
`

// Claude Code: the same in a 42x13 pane: the footer is cut to "esc to int…".
const ccRealWorkingNarrow = `  motion. Galileo Galilei, in the early
❯ Later, say PLUM.
❯ And then say PEAR.
  ⎿  Queued · ctrl+x ctrl+s to send now
   ✘ Auto-update failed: no write permi…
──────────────────────────────────────────
❯ Press up to edit queued messages
──────────────────────────────────────────
  ⏵⏵ bypass permissions on · esc to int…
`

// Claude Code: after an interrupt a queued message started its own turn.
const ccRealAfterInterrupt = `❯ And then say PEAR.
● Calling kyber-request-reply 2 times…
✽ Flowing… (3s · ↓ 342 tokens · thought for 1s)
  ⎿  Tip: Send a message mid-task to steer Claude
                                           ✘ Auto-update failed: no write permission to npm prefix · Run claude doctor
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt
`

// Codex: idle after an interrupt.
const cxRealIdle = `  development. From the early wind-powered machines of Persia to the iconic wooden windmills of the Netherlands and the
  enormous offshore wind turbines of the twenty-first century, each generation has adapted wind power to its particular
  circumstances. Changes
■ Conversation interrupted - use /feedback if something went wrong
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~ · Run sleep command
  ← for agents · ? for shortcuts
`

// Codex: a turn running, before any output: the Working line stands directly above the composer.
const cxRealWorkingThinking = `• I’ll use the required task tracker, then write the essay from general knowledge without research, drafting, or word-
  counting tools.
    ▸ Called kyber_request_reply.set_goal
• Working (5s • esc to interrupt)
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~ · Run sleep command
  ← for agents · ? for shortcuts
`

// Codex: a turn running while its answer streams: no Working line, the last footer line carries the hint.
const cxRealWorkingStreaming = `  enabled technologies such as satellite navigation and modern computer networks. Today, clocks are so deeply integrated
  into everyday life that their importance often goes unnoticed.
  Understanding the history of clocks provides insight into humanity’s enduring desire to understand the natural world,
  establish
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~ · Run sleep command
  ← for agents · esc to interrupt
`

// Codex: the same in a 42x13 pane.
const cxRealWorkingNarrow = `  ago, understanding seasonal cycles
  became increasingly important. Farmers
  needed to anticipate rainfall, planting
  seasons, and harvest periods to
──────────────────────────────────────────
› Ask Codex to do anything
──────────────────────────────────────────
  GPT-6.3-Astra default · ~ · Run sleep c…
  ← for agents · esc to interrupt
`

// Codex: idle after an interrupt.
const cxRealAfterInterrupt = `  of the sun, moon, and stars eventually contributed to the development of calendars and astronomical traditions.
  Ancient monuments such as Stonehenge in England demonstrate the importance prehistoric communities placed on celestial
  events. Its alignment with the solstices suggests that its builders possessed considerable knowledge of the
■ Conversation interrupted - use /feedback if something went wrong
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
› Ask Codex to do anything
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  GPT-6.3-Astra default · ~ · Run sleep command
  ← for agents · ? for shortcuts
`
