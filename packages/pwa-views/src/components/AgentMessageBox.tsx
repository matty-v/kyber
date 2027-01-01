import { useEffect, useRef, useState } from 'react'
import { Button } from './Button'
import { useSendAgentMessage } from '../hooks/useSessionInput'
import { hapticImpact } from '../lib/telegram'
import { agentMessageTooLong, type SessionInputOutcome } from '../lib/sessionInput'

// AgentMessageBox sends the operator's message to a running agent as a new
// prompt (POST /message). The text is the page's state, not this box's: on
// the phone screen the question card takes the box's place while the agent
// is asking, and what was typed has to be there when the box comes back.
//
// A message that went through clears the box and says nothing (the terminal
// above shows it arrive). One that did not keeps the text and says why in
// one line under the box.
//
// `docked` is the phone screen: the box full width with Send beneath it,
// shown once there is something to send. `inline` is the desktop Overview:
// Send beside the box. Enter sends only where there is a keyboard and a
// mouse (a fine pointer) and never while an input method is composing; on a
// phone Enter is a new line and Send is the button.

interface Props {
  agentName: string
  /** The draft, held by the page. */
  value: string
  onChange: (text: string) => void
  variant?: 'docked' | 'inline'
}

const finePointer = () => typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(pointer: fine)').matches

export function AgentMessageBox({ agentName, value, onChange, variant = 'inline' }: Props) {
  const send = useSendAgentMessage(agentName)
  const [sending, setSending] = useState(false)
  const [failure, setFailure] = useState<SessionInputOutcome | null>(null)
  const busy = useRef(false)
  const box = useRef<HTMLTextAreaElement>(null)
  const docked = variant === 'docked'
  const text = value.trim()
  const tooLong = agentMessageTooLong(value)
  const canSend = text !== '' && !tooLong && !sending

  // Grows with the text so all of it can be read, then scrolls; back to one
  // row when the box is cleared.
  useEffect(() => {
    const el = box.current
    if (!el) return
    el.style.height = 'auto'
    if (value !== '') el.style.height = `${el.scrollHeight + 2}px`
  }, [value])

  async function submit() {
    if (busy.current || text === '' || tooLong) return
    busy.current = true
    hapticImpact()
    setSending(true)
    setFailure(null)
    const outcome = await send(text)
    busy.current = false
    setSending(false)
    if (outcome.kind === 'ok') {
      onChange('')
      return
    }
    setFailure(outcome)
  }

  return (
    <form
      data-testid="agent-message-box"
      className="min-w-0"
      onSubmit={(e) => {
        e.preventDefault()
        void submit()
      }}
    >
      <div className={`flex gap-2 ${docked ? 'flex-col' : 'flex-row items-end'}`}>
        <textarea
          ref={box}
          rows={1}
          value={value}
          // Not disabled while sending: that would drop the phone's keyboard.
          readOnly={sending}
          aria-label={`Message ${agentName}`}
          placeholder={`Message ${agentName}…`}
          enterKeyHint={docked ? 'enter' : 'send'}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={(e) => {
            if (e.key !== 'Enter' || e.shiftKey || e.altKey || e.ctrlKey || e.metaKey) return
            if (e.nativeEvent.isComposing || !finePointer()) return
            e.preventDefault()
            void submit()
          }}
          className="max-h-[40dvh] min-h-[44px] w-full min-w-0 resize-none overflow-y-auto rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-base text-text-primary placeholder-text-disabled focus:border-accent focus:outline-none sm:text-sm"
        />
        {(!docked || text !== '') && (
          <Button type="submit" variant="primary" size="lg" className={docked ? 'w-full active:scale-[0.98] active:brightness-90' : 'shrink-0'} disabled={!canSend} loading={sending}>
            Send
          </Button>
        )}
      </div>
      {tooLong && <p className="mt-1 text-xs text-danger">That is too long to send.</p>}
      <p role="status" className={`mt-1 text-sm empty:hidden ${failure?.kind === 'warning' ? 'text-warning' : 'text-danger'}`}>
        {failure?.message ?? ''}
      </p>
    </form>
  )
}
