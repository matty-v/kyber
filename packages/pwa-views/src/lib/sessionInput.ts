// What the console says after a message was sent to an agent or its turn was
// interrupted (POST /message, POST /interrupt). Kept free of React, like
// lib/pendingQuestion.ts.

import { PENDING_ANSWER_MAX_TEXT_BYTES, pendingAnswerTextBytes } from './pendingQuestion'

/** A message's limit: the same as an answer's text, in UTF-8 bytes. */
export const AGENT_MESSAGE_MAX_TEXT_BYTES = PENDING_ANSWER_MAX_TEXT_BYTES

/**
 * The height the message box adds to the phone screen while empty, in CSS
 * pixels: one 44 px row and the 8 px gap under it. The phone terminal's
 * reserved height (AgentFocusScreen) grows by it.
 */
export const AGENT_MESSAGE_BOX_PX = 52

/** Whether the text, as it would be sent, is over the server's limit. */
export function agentMessageTooLong(text: string): boolean {
  return pendingAnswerTextBytes(text.trim()) > AGENT_MESSAGE_MAX_TEXT_BYTES
}

/**
 * What became of a message or an interrupt.
 * - ok: the keys were sent
 * - warning: nothing was sent, and trying again later may work
 * - error: nothing more can be done from here, or what happened is not known
 */
export interface SessionInputOutcome {
  kind: 'ok' | 'warning' | 'error'
  /** Plain words for the operator; empty for `ok`. */
  message: string
}

const OK: SessionInputOutcome = { kind: 'ok', message: '' }

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)

export function sessionInputSucceeded(): SessionInputOutcome {
  return OK
}

/**
 * The outcome of a message or interrupt request that threw, in plain words.
 * The server finishes typing even when the connection drops, so a request
 * that got no response may have gone through.
 */
export function sessionInputFailed(error: unknown, agentName: string, action: 'message' | 'interrupt'): SessionInputOutcome {
  const status = isRecord(error) && typeof error.status === 'number' ? error.status : 0
  const code = isRecord(error) && typeof error.code === 'string' ? error.code : ''
  const message = action === 'message'
  if (status === 0) {
    return { kind: 'error', message: message ? `Could not confirm that ${agentName} got the message. Check the terminal.` : `Could not confirm that ${agentName} was interrupted. Check the terminal.` }
  }
  if (status === 401) return { kind: 'error', message: 'You are signed out. Sign in and try again.' }
  if (status === 403) return { kind: 'error', message: message ? `This key cannot send messages to ${agentName}.` : `This key cannot interrupt ${agentName}.` }
  if (status === 400) return { kind: 'error', message: 'That message cannot be sent. It may be empty or too long.' }
  if (status === 404) {
    // An agent that is gone, or a control plane without these routes.
    return { kind: 'error', message: message ? `${agentName} cannot take messages from here.` : `${agentName} cannot be interrupted from here.` }
  }
  switch (code) {
    case 'dialog_open':
      return { kind: 'warning', message: `${agentName} has a dialog open in its terminal. Answer it first.` }
    case 'not_working':
      return { kind: 'warning', message: `${agentName} is not working on anything right now.` }
    case 'busy':
      return { kind: 'warning', message: `Something else is typing into ${agentName}. Try again in a moment.` }
    case 'session_restart_in_progress':
      return { kind: 'warning', message: `${agentName} is restarting its session. Try again in a moment.` }
    case 'agent_not_running':
      return { kind: 'warning', message: `${agentName} is not running.` }
    case 'agent_session_absent':
      return { kind: 'warning', message: `${agentName} has no session open right now. Try again in a moment.` }
    case 'runtime_image_too_old':
      return { kind: 'error', message: message ? `${agentName} needs an update before it can take messages.` : `${agentName} needs an update before it can be interrupted from here.` }
    case 'unsupported':
      return { kind: 'error', message: message ? `${agentName} cannot take messages from here.` : `${agentName} cannot be interrupted from here.` }
  }
  if (status === 501) {
    return { kind: 'error', message: message ? `${agentName} needs an update before it can take messages.` : `${agentName} needs an update before it can be interrupted from here.` }
  }
  return { kind: 'error', message: message ? 'That may not have gone through. Check the terminal before sending it again.' : `${agentName} could not be interrupted. Open the terminal.` }
}
