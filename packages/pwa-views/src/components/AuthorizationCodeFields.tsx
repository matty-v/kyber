import { useEffect, useRef, useState } from 'react'
import { generatePkcePair, pkceChallenge } from '../lib/pkce'
import { authorizationUrl } from '../lib/runtime-contract'
import type { RuntimeDescriptor } from '../lib/types'
import { Button } from './Button'

export interface AuthorizationSession {
  verifier: string
  state: string
  code: string
}

/** Provider login uses a real link: asynchronous PKCE must not consume the
 * browser's click activation before opening a tab on mobile. Credentials and
 * the verifier remain in this page's memory, never browser storage. */
export function AuthorizationCodeFields({ auth, providerName, session, onChange, id, disabled = false }: {
  auth: RuntimeDescriptor['authModes'][number]
  providerName: string
  session: AuthorizationSession
  onChange: (session: AuthorizationSession) => void
  id: string
  disabled?: boolean
}) {
  const active = useRef(true)
  useEffect(() => { active.current = true; return () => { active.current = false } }, [])
  const latest = useRef({ session, onChange })
  latest.current = { session, onChange }
  const [prepared, setPrepared] = useState<{ verifier: string; state: string; url: string; provider: string }>()
  const [error, setError] = useState<string>()
  const [retry, setRetry] = useState(0)
  const params = JSON.stringify(auth.authorizationParams ?? {})

  useEffect(() => {
    let canceled = false
    setError(undefined)
    async function prepare() {
      try {
        const pair = session.verifier
          ? { verifier: session.verifier, challenge: await pkceChallenge(session.verifier) }
          : await generatePkcePair()
        const state = session.state || crypto.randomUUID()
        const url = authorizationUrl({ ...auth, authorizationParams: JSON.parse(params) }, pair.challenge, state)
        if (!url || new URL(url).protocol !== 'https:') throw new Error('invalid provider URL')
        if (canceled) return
        if (!session.verifier || !session.state) latest.current.onChange({ verifier: pair.verifier, state, code: '' })
        setPrepared({ verifier: pair.verifier, state, url, provider: `${auth.authorizationUrl}:${params}` })
      } catch {
        if (!canceled) setError('Could not prepare sign-in. Try again in a secure browser tab.')
      }
    }
    void prepare()
    return () => { canceled = true }
    // Provider metadata is a value contract; caller object identity is irrelevant.
  }, [auth.authorizationUrl, params, session.verifier, session.state, retry])

  const ready = prepared?.provider === `${auth.authorizationUrl}:${params}` && prepared?.verifier === session.verifier && prepared?.state === session.state && Boolean(session.verifier)

  async function paste() {
    const current = session
    const isCurrent = () => active.current && latest.current.session.verifier === current.verifier && latest.current.session.state === current.state
    try {
      const code = await navigator.clipboard.readText()
      // A pending clipboard permission must not restore an old login attempt.
      if (!isCurrent() || latest.current.session.code !== current.code) return
      latest.current.onChange({ ...latest.current.session, code })
      setError(undefined)
    } catch {
      if (!isCurrent()) return
      setError('Clipboard access is unavailable. Tap the code field and use your keyboard’s Paste action.')
    }
  }

  return (
    <div className="min-w-0 space-y-3">
      {ready ? (
        <a href={disabled ? undefined : prepared!.url} aria-disabled={disabled || undefined} target="_blank" rel="noopener noreferrer"
          className="inline-flex min-h-11 items-center rounded-lg border border-border-default bg-surface-overlay px-4 py-2 text-sm font-medium text-text-primary focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">
          Open {providerName} login ↗
        </a>
      ) : !error && <p role="status" className="text-sm text-text-muted">Preparing sign-in…</p>}
      <p className="text-xs text-text-muted">The provider opens in a new tab. Sign in, copy the authorization code, then return here. Keep this Kyber tab open. No shell is needed.</p>
      {ready && <>
        <label htmlFor={id} className="block text-xs font-medium text-text-muted">Paste authorization code</label>
        <textarea disabled={disabled} id={id} value={session.code} rows={3} autoComplete="off" autoCorrect="off" autoCapitalize="none" spellCheck={false}
          onChange={event => { onChange({ ...session, code: event.target.value }); setError(undefined) }}
          placeholder="code#state or full callback URL"
          className="block w-full min-w-0 resize-y rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-base text-text-primary placeholder-text-disabled focus:border-accent focus:outline-none sm:text-sm" />
        <div className="flex flex-wrap gap-2">
          <Button type="button" variant="secondary" size="lg" disabled={disabled} onClick={() => void paste()}>Paste code</Button>
          <Button type="button" variant="ghost" size="lg" disabled={disabled} onClick={() => { setPrepared(undefined); onChange({ verifier: '', state: '', code: '' }) }}>Start again</Button>
        </div>
      </>}
      {error && <div role="alert" className="space-y-2 text-xs text-danger">
        <p>{error}</p>
        {!ready && <Button type="button" variant="secondary" size="lg" disabled={disabled} onClick={() => setRetry(value => value + 1)}>Try again</Button>}
      </div>}
    </div>
  )
}
