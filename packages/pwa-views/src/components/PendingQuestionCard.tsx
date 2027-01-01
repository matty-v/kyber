import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Button } from './Button'
import { Card } from './Card'
import { TerminalKeys } from './TerminalKeys'
import { useAnswerPendingQuestion, usePendingQuestion } from '../hooks/usePendingQuestion'
import { PENDING_ANSWER_MAX_TEXT_BYTES, pendingAnswerTextBytes, type PendingAnswerOutcome } from '../lib/pendingQuestion'
import type { PendingQuestion, PendingQuestionAnswer, PendingQuestionItem } from '../lib/types'

// PendingQuestionCard shows the question the agent's harness is asking its
// operator (MAT-259) and answers it (MAT-260). It renders nothing unless a
// question is pending. When the harness is waiting for input but what it
// asks could not be read (kind `other`: a permission prompt, any dialog no
// reader knows), the card says where to look and, when the page says the
// agent takes keys from here (`terminalKeys`), offers the terminal keys
// under that line: single keys the operator chooses, never text. Without
// them the wait could only be answered in the terminal.
// The stream is open only while `enabled` and the tab is visible.
//
// A prompt the harness drew on its own screen (kind `prompt`, MAT-264: Claude
// Code's "Trust this folder?") is shown as its title, the text under it and
// one button per choice. One tap answers it. It takes no text, so the card
// has no text box and no Send for it.
//
// `onShowingChange` is told whether the card is showing something the agent
// is waiting on (a question, a prompt, or a wait it cannot read), so the page
// can say "Waiting on you" in the agent's state pill without a second stream.
// It is told `false` when the card goes away.
//
// `onSent` is told, once per answer that went through (the agent is no longer
// asking), what was answered: the chosen label(s) or the typed text, cut to
// PENDING_ANSWER_SUMMARY_MAX characters. It is for showing, never for storing.
//
// The phone agent screen docks the card at the bottom of the page
// (`variant="docked"`: a grab-handle bar, the text box full width with Send beneath it)
// and, because the card owns the only stream, hands it what to render while
// nothing is being asked (`fallback`) and a control for the card's title row
// (`headerAction`). None of the three changes what the card does.
export const PENDING_ANSWER_SUMMARY_MAX = 80

interface Props {
  agentName: string
  enabled: boolean
  onSent?: (summary: string) => void
  onShowingChange?: (showing: boolean) => void
  variant?: 'card' | 'docked'
  /**
   * Whether a wait that cannot be read (kind `other`) gets the terminal
   * keys: sessionKeysAvailable for this agent. Both variants show them.
   */
  terminalKeys?: boolean
  fallback?: ReactNode
  headerAction?: ReactNode
}

export function PendingQuestionCard({ agentName, enabled, onSent, onShowingChange, variant = 'card', terminalKeys = false, fallback = null, headerAction }: Props) {
  const state = usePendingQuestion(agentName, enabled)
  const showing = state.status === 'pending'
  // The latest callback, so a new function per render does not re-report.
  const report = useRef(onShowingChange)
  report.current = onShowingChange
  useEffect(() => {
    report.current?.(showing)
  }, [showing, agentName])
  useEffect(() => () => report.current?.(false), [])
  if (state.status !== 'pending') return <>{fallback}</>
  const { question } = state
  const docked = variant === 'docked'
  return (
    <Card className={`min-w-0 [overflow-wrap:anywhere] ${docked ? 'max-h-[80dvh] overflow-y-auto rounded-2xl border-border-default pt-2 shadow-lg' : ''}`}>
      {/* Decoration only: nothing can be dragged. */}
      {docked && <div aria-hidden data-testid="question-handle" className="mx-auto mb-3 h-1 w-10 rounded-full bg-border-strong" />}
      <div className="flex items-center gap-2">
        <h2 className="min-w-0 flex-1 text-sm font-semibold text-text-primary">{agentName} is asking</h2>
        {headerAction}
      </div>
      {question.kind === 'other' && <p className="mt-2 text-sm text-text-muted">Open the terminal to see it.</p>}
      {question.kind === 'other' && terminalKeys && <TerminalKeys agentName={agentName} className="mt-3" />}
      {(question.kind === 'question' || question.kind === 'prompt') && question.questions.length > 0 && (
        // Keyed by the question: what was chosen or typed for one question
        // never carries over to the next.
        <AnswerForm key={`${agentName}\n${question.id}`} agentName={agentName} question={question} onSent={onSent} docked={docked} />
      )}
    </Card>
  )
}

// What an answer said, for showing back to the operator: each question's
// chosen label(s) and typed text, in the order asked.
function answerSummary(question: PendingQuestion, answers: PendingQuestionAnswer[]): string {
  const parts = answers.map((a) => {
    const options = question.questions.find((q) => q.index === a.index)?.options ?? []
    const chosen = 'options' in a ? a.options : 'option' in a ? [a.option] : []
    const text = 'text' in a ? a.text ?? '' : ''
    return [...chosen.map((o) => options[o]?.label ?? ''), text].filter(Boolean).join(', ')
  })
  const summary = parts.filter(Boolean).join('; ').replace(/\s+/g, ' ').trim()
  return summary.length > PENDING_ANSWER_SUMMARY_MAX ? `${summary.slice(0, PENDING_ANSWER_SUMMARY_MAX - 1)}…` : summary
}

// What the operator has chosen or typed for one question, by its index.
interface Draft {
  // The chosen option of a single-select question.
  option: number | null
  // The chosen options of a multiSelect question.
  options: number[]
  text: string
}

const EMPTY: Draft = { option: null, options: [], text: '' }

const tooLong = (text: string) => pendingAnswerTextBytes(text.trim()) > PENDING_ANSWER_MAX_TEXT_BYTES

// The answer a draft amounts to, or null while the question is unanswered.
// A single-select answer is its option or the text, never both: choosing one
// clears the other. A multiSelect answer is its options and, if typed, text.
function answerFor(q: PendingQuestionItem, draft: Draft): PendingQuestionAnswer | null {
  const text = draft.text.trim()
  if (text !== '' && tooLong(text)) return null
  if (q.multiSelect) {
    if (draft.options.length === 0 && text === '') return null
    const options = [...draft.options].sort((a, b) => a - b)
    return text === '' ? { index: q.index, options } : { index: q.index, options, text }
  }
  if (draft.option !== null) return { index: q.index, option: draft.option }
  return text === '' ? null : { index: q.index, text }
}

const outcomeColor: Record<PendingAnswerOutcome['kind'], string> = {
  sent: 'text-success',
  failed: 'text-danger',
  partial: 'text-danger',
  busy: 'text-warning',
  unsupported: 'text-warning',
  unconfirmed: 'text-warning',
  changed: 'text-warning',
  denied: 'text-danger',
  too_old: 'text-warning',
}

function AnswerForm({ agentName, question, onSent, docked }: { agentName: string; question: PendingQuestion; onSent?: (summary: string) => void; docked: boolean }) {
  const answer = useAnswerPendingQuestion(agentName)
  const [drafts, setDrafts] = useState<Record<number, Draft>>({})
  const [sending, setSending] = useState(false)
  const busy = useRef(false)
  // Codex lists only the questions still unanswered under one id, so the
  // list can change without the id changing. "Sent" belongs to the questions
  // that were listed when it was sent: once the list has changed it is said
  // no longer, and the questions left can be answered. Anything else (it
  // failed, it went through in part, it could not be confirmed) stays until
  // the next send: a shorter list does not make it untrue.
  const listed = question.questions.map((q) => q.index).join(',')
  const [outcome, setOutcome] = useState<{ listed: string; value: PendingAnswerOutcome } | null>(null)
  const shown = outcome && (outcome.value.kind !== 'sent' || outcome.listed === listed) ? outcome.value : null
  // Sent: the card clears when the stream reports no question. Denied, too
  // old or a kind of question that cannot be answered here: trying again
  // cannot work. A prompt is the exception for "cannot be answered here":
  // that is said of the one choice tapped (a row above the prompt's cursor
  // cannot be reached), and the other choices may still go through.
  const prompt = question.kind === 'prompt'
  const locked = sending || shown?.kind === 'sent' || shown?.kind === 'denied' || shown?.kind === 'too_old' || (shown?.kind === 'unsupported' && !prompt)
  const formId = useId()

  // One single-select question is answered by one tap, or by Send: for text,
  // and for an option that is already chosen (one chosen while this was one
  // of several questions, or one whose send did not go through). Anything
  // else is chosen per question and sent together.
  const single = question.questions.length === 1 && !question.questions[0].multiSelect
  // A prompt takes one of its options and nothing else: no text box, no Send.
  const draftOf = (q: PendingQuestionItem) => drafts[q.index] ?? EMPTY
  const update = (q: PendingQuestionItem, change: Partial<Draft>) => setDrafts((d) => ({ ...d, [q.index]: { ...(d[q.index] ?? EMPTY), ...change } }))

  async function send(answers: PendingQuestionAnswer[]) {
    if (busy.current) return
    busy.current = true
    setSending(true)
    setOutcome(null)
    const value = await answer({ id: question.id, answers })
    busy.current = false
    setSending(false)
    setOutcome({ listed, value })
    if (value.kind === 'sent') onSent?.(answerSummary(question, answers))
  }

  const answers = question.questions.map((q) => answerFor(q, draftOf(q)))
  const complete = answers.every((a) => a !== null)

  function choose(q: PendingQuestionItem, option: number) {
    if (q.multiSelect) {
      const chosen = draftOf(q).options
      update(q, { options: chosen.includes(option) ? chosen.filter((o) => o !== option) : [...chosen, option] })
      return
    }
    if (single) {
      update(q, { option, text: '' })
      void send([{ index: q.index, option }])
      return
    }
    update(q, { option: draftOf(q).option === option ? null : option, text: '' })
  }

  return (
    <form
      className="mt-3"
      onSubmit={(e) => {
        e.preventDefault()
        if (complete && !locked) void send(answers as PendingQuestionAnswer[])
      }}
    >
      <div className="space-y-4 divide-y divide-border-subtle [&>*+*]:pt-4">
        {question.questions.map((q, i) => {
          const draft = draftOf(q)
          const name = question.questions.length > 1 ? ` to question ${i + 1}` : ''
          const textId = `${formId}-q${q.index}`
          return (
            <div key={q.index}>
              {q.header && <p className="mb-1 text-xs font-medium text-text-secondary">{q.header}</p>}
              <p id={textId} className={`whitespace-pre-wrap text-sm leading-relaxed text-text-primary ${prompt ? 'font-medium' : ''}`}>
                {q.text}
              </p>
              {q.detail && <p data-testid="prompt-detail" className="mt-2 whitespace-pre-line text-sm leading-relaxed text-text-secondary">{q.detail}</p>}
              {q.multiSelect && q.options.length > 0 && <p className="mt-1 text-xs text-text-muted">Choose any that apply.</p>}
              {q.options.length > 0 && (
                // The group says which question these buttons answer.
                <div role="group" aria-label={q.header || q.text} className="mt-3">
                  <ul className="space-y-2">
                  {q.options.map((o, j) => {
                    const chosen = q.multiSelect ? draft.options.includes(j) : draft.option === j
                    return (
                      <li key={j}>
                        <button
                          type="button"
                          disabled={locked}
                          aria-pressed={chosen}
                          onClick={() => choose(q, j)}
                          className={`flex min-h-[44px] w-full flex-col items-start justify-center rounded-lg border px-3 py-2 text-left text-sm leading-snug text-text-primary transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring disabled:cursor-not-allowed disabled:opacity-50 ${
                            chosen ? 'border-accent bg-accent/10' : 'border-border-default bg-surface-overlay hover:bg-border-default'
                          }`}
                        >
                          <span className="font-medium">{o.label}</span>
                          {o.description && <span className="mt-0.5 block text-xs leading-normal text-text-secondary">{o.description}</span>}
                        </button>
                      </li>
                    )
                  })}
                  </ul>
                </div>
              )}
              {!prompt && (
              <div className={`mt-3 flex gap-2 ${docked ? 'flex-col' : 'flex-col sm:flex-row sm:items-end'}`}>
                <textarea
                  rows={2}
                  value={draft.text}
                  disabled={locked}
                  aria-label={`Type an answer${name}`}
                  aria-describedby={textId}
                  placeholder={q.options.length === 0 ? 'Type an answer' : q.multiSelect ? 'Add your own answer' : 'Or type an answer'}
                  // Typing an answer to a single-select question replaces a chosen option.
                  // Grows with the answer so all of it can be read, then scrolls.
                  onInput={(e) => {
                    const el = e.currentTarget
                    el.style.height = 'auto'
                    el.style.height = `${el.scrollHeight + 2}px`
                  }}
                  onChange={(e) => update(q, q.multiSelect ? { text: e.target.value } : { text: e.target.value, option: e.target.value.trim() === '' ? draft.option : null })}
                  className="max-h-[40dvh] min-h-[44px] w-full min-w-0 resize-y overflow-y-auto rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-base text-text-primary placeholder-text-disabled focus:border-accent focus:outline-none disabled:cursor-not-allowed disabled:opacity-50 sm:text-sm"
                />
                {single && (
                  <Button type="submit" variant="primary" size="lg" className={docked ? 'w-full' : 'w-full sm:w-auto'} disabled={locked || !complete}>
                    Send
                  </Button>
                )}
              </div>
              )}
              {tooLong(draft.text) && <p className="mt-1 text-xs text-danger">That is too long to send.</p>}
            </div>
          )
        })}
      </div>
      {!single && (
        <Button type="submit" variant="primary" size="lg" className="mt-4 w-full sm:w-auto" disabled={locked || !complete}>
          Send
        </Button>
      )}
      <p role="status" className={`text-sm empty:hidden ${single ? 'mt-3' : 'mt-2'} ${sending || !shown ? 'text-text-muted' : outcomeColor[shown.kind]}`}>
        {sending ? 'Sending…' : (shown?.message ?? '')}
      </p>
    </form>
  )
}
