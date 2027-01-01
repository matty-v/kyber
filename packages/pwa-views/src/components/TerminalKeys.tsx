import { useRef, useState } from 'react'
import { useSendAgentKey } from '../hooks/useSessionInput'
import type { SessionInputOutcome } from '../lib/sessionInput'
import { hapticImpact } from '../lib/telegram'
import type { AgentTerminalKey } from '../lib/types'

// TerminalKeys is a row of keys the operator can press in the agent's
// terminal without opening it (POST /key): the safety net for a wait the
// console cannot read, such as a permission prompt. Each button sends that
// ONE key; there is no text box, because the route takes none.
//
// The keys are sent whatever the terminal shows: the operator chooses, as
// at the keyboard. A key that went through says nothing (the terminal shows
// what it did); one that did not says why in one line under the row. While a
// key is on its way every button is disabled, so two taps cannot overtake
// each other.
//
// Show it only when sessionKeysAvailable (lib/design/agent-actions) says the
// agent takes keys from here.

interface Key {
  key: AgentTerminalKey
  /** What the button shows. */
  face: string
  /** What a screen reader says. */
  label: string
}

// The order an operator needs them in: move, confirm, cancel, then the
// numbered choices most prompts have.
const KEYS: Key[] = [
  { key: 'up', face: '↑', label: 'Up' },
  { key: 'down', face: '↓', label: 'Down' },
  { key: 'enter', face: '⏎', label: 'Enter' },
  { key: 'escape', face: 'esc', label: 'Escape' },
  { key: '1', face: '1', label: '1' },
  { key: '2', face: '2', label: '2' },
  { key: '3', face: '3', label: '3' },
]

interface Props {
  agentName: string
  className?: string
}

export function TerminalKeys({ agentName, className = '' }: Props) {
  const send = useSendAgentKey(agentName)
  // The key on its way, if any.
  const [sending, setSending] = useState<AgentTerminalKey | null>(null)
  const [failure, setFailure] = useState<SessionInputOutcome | null>(null)
  const busy = useRef(false)

  async function press(key: AgentTerminalKey) {
    if (busy.current) return
    busy.current = true
    hapticImpact()
    setSending(key)
    setFailure(null)
    const outcome = await send(key)
    busy.current = false
    setSending(null)
    if (outcome.kind !== 'ok') setFailure(outcome)
  }

  return (
    <div data-testid="terminal-keys" className={`min-w-0 ${className}`}>
      <div role="group" aria-label="Terminal keys">
        <p aria-hidden className="mb-2 text-xs font-medium text-text-secondary">Terminal keys</p>
        <div className="grid grid-cols-7 gap-1.5">
          {KEYS.map(({ key, face, label }) => (
            <button
              key={key}
              type="button"
              aria-label={label}
              // Shown pressed while this key is on its way.
              data-pressed={sending === key ? 'true' : undefined}
              aria-busy={sending === key}
              disabled={sending !== null}
              onClick={() => void press(key)}
              className={`flex min-h-[44px] min-w-0 items-center justify-center rounded-lg border px-1 font-mono text-sm font-semibold text-text-primary transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring active:border-accent active:bg-accent/10 disabled:cursor-not-allowed disabled:opacity-50 ${
                sending === key ? 'border-accent bg-accent/10' : 'border-border-default bg-surface-overlay hover:bg-border-default'
              }`}
            >
              {face}
            </button>
          ))}
        </div>
      </div>
      <p role="status" className={`mt-2 text-sm empty:hidden ${failure?.kind === 'warning' ? 'text-warning' : 'text-danger'}`}>
        {failure?.message ?? ''}
      </p>
    </div>
  )
}
