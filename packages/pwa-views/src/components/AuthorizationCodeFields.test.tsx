import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { AuthorizationCodeFields, type AuthorizationSession } from './AuthorizationCodeFields'
import { legacyRuntimeContracts } from '../lib/runtime-contract'
import { pkceChallenge } from '../lib/pkce'

const auth = legacyRuntimeContracts[0].authModes[0]
function Form() {
  const [session, setSession] = useState<AuthorizationSession>({ verifier: '', state: '', code: '' })
  return <><AuthorizationCodeFields auth={auth} providerName="Claude Code" id="code" session={session} onChange={setSession} />
    <output data-testid="verifier">{session.verifier}</output></>
}

afterEach(() => vi.restoreAllMocks())

describe('native authorization-code login', () => {
  it('prepares a valid PKCE browser link without opening a popup', async () => {
    const open = vi.spyOn(window, 'open')
    render(<Form />)
    const link = await screen.findByRole('link', { name: /Open Claude Code login/ })
    const url = new URL(link.getAttribute('href')!)
    expect(url.protocol).toBe('https:')
    expect(url.searchParams.get('code_challenge_method')).toBe('S256')
    expect(url.searchParams.get('code_challenge')).toBe(await pkceChallenge(screen.getByTestId('verifier').textContent!))
    expect(url.searchParams.get('state')).toBeTruthy()
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', 'noopener noreferrer')
    expect(open).not.toHaveBeenCalled()
  })

  it('pastes with an explicit gesture and resets the code and PKCE on retry', async () => {
    const user = userEvent.setup()
    const read = vi.spyOn(navigator.clipboard, 'readText').mockResolvedValue('returned-code#state')
    render(<Form />)
    const oldURL = (await screen.findByRole('link', { name: /Open Claude/ })).getAttribute('href')
    expect(read).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Paste code' }))
    expect(screen.getByLabelText('Paste authorization code')).toHaveValue('returned-code#state')
    await user.click(screen.getByRole('button', { name: 'Start again' }))
    await waitFor(() => expect(screen.getByRole('link', { name: /Open Claude/ }).getAttribute('href')).not.toBe(oldURL))
    expect(screen.getByLabelText('Paste authorization code')).toHaveValue('')
  })

  it('keeps normal input usable when clipboard permission is denied', async () => {
    const user = userEvent.setup()
    vi.spyOn(navigator.clipboard, 'readText').mockRejectedValue(new Error('permission denied'))
    render(<Form />)
    await screen.findByRole('link', { name: /Open Claude/ })
    await user.click(screen.getByRole('button', { name: 'Paste code' }))
    expect(screen.getByRole('alert')).toHaveTextContent('keyboard’s Paste')
    await user.type(screen.getByLabelText('Paste authorization code'), 'manual-code')
    expect(screen.getByLabelText('Paste authorization code')).toHaveValue('manual-code')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('ignores a clipboard response from a canceled attempt', async () => {
    const user = userEvent.setup()
    let finish!: (value: string) => void
    vi.spyOn(navigator.clipboard, 'readText').mockReturnValue(new Promise(resolve => { finish = resolve }))
    render(<Form />)
    const oldURL = (await screen.findByRole('link', { name: /Open Claude/ })).getAttribute('href')
    await user.click(screen.getByRole('button', { name: 'Paste code' }))
    await user.click(screen.getByRole('button', { name: 'Start again' }))
    await waitFor(() => expect(screen.getByRole('link', { name: /Open Claude/ }).getAttribute('href')).not.toBe(oldURL))
    finish('stale-code')
    await waitFor(() => expect(screen.getByLabelText('Paste authorization code')).toHaveValue(''))
  })

  it('does not overwrite text typed while clipboard permission was pending', async () => {
    const user = userEvent.setup()
    let finish!: (value: string) => void
    vi.spyOn(navigator.clipboard, 'readText').mockReturnValue(new Promise(resolve => { finish = resolve }))
    render(<Form />)
    await screen.findByRole('link', { name: /Open Claude/ })
    await user.click(screen.getByRole('button', { name: 'Paste code' }))
    await user.type(screen.getByLabelText('Paste authorization code'), 'newer-manual-code')
    finish('older-clipboard-code')
    await waitFor(() => expect(screen.getByLabelText('Paste authorization code')).toHaveValue('newer-manual-code'))
  })

})
