import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

// Layout pulls in CommandPalette (useAgents/useMachines) and ClusterIdentifier
// (useLiveVersion). Mock the data layer so the test renders without a server —
// same hook-level-mock pattern as CommandPalette.test.tsx / App.prefix.test.tsx.
vi.mock('../hooks/useAPI', () => {
  const emptyList = { data: [], isLoading: false, error: null }
  return {
    useAgents: () => emptyList,
    useMachines: () => emptyList,
    // Layout renders UpgradeBanner, which watches the in-flight upgrade run.
    useUpdates: () => ({ data: undefined, isError: false }),
  }
})

vi.mock('../hooks/useLiveVersion', () => ({
  useLiveVersion: () => ({ unreachable: false }),
}))

import { Layout } from './Layout'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'
import { RoutePrefixProvider, type BackTo } from '../lib/route-prefix'
import { TooltipProvider } from './ui/tooltip'
import { useChromeless } from '../lib/chromeless'

function ChromelessProbe() {
  return <output data-testid="chromeless">{String(useChromeless())}</output>
}

const mockCluster: Cluster = {
  id: 'abc',
  name: 'kyber-test',
  baseURL: 'https://test.example/',
  apiKey: 'sk-test',
  version: '1.6.0',
  capabilities: ['agents', 'machines'],
}

// jsdom polyfills the Layout subtree relies on (mirror App.prefix.test.tsx).
if (typeof globalThis.ResizeObserver === 'undefined') {
  ;(globalThis as unknown as { ResizeObserver: unknown }).ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
}
if (
  typeof Element !== 'undefined' &&
  typeof Element.prototype.scrollIntoView !== 'function'
) {
  Element.prototype.scrollIntoView = function () {}
}

function renderLayout(initialPath: string, backTo?: BackTo, cluster: Cluster = mockCluster, chromeless?: boolean) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <MemoryRouter initialEntries={[initialPath]}>
      <QueryClientProvider client={qc}>
        <TooltipProvider>
            <ClusterProvider value={cluster}>
              <RoutePrefixProvider prefix="" backTo={backTo}>
                <Layout chromeless={chromeless}>
                  <div>page content</div>
                  <ChromelessProbe />
                </Layout>
              </RoutePrefixProvider>
            </ClusterProvider>
        </TooltipProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

// These lock the react-router-dom NavLink/Link surface the Layout depends on —
// the `isActive` render-prop and `end`-prop semantics — which is the bit most
// exposed to a react-router major bump (#413: v6 → v7 peer widen). NavLink sets
// aria-current="page" on the active link; we assert via aria-current (router-
// provided, robust) plus the active class token the render-prop applies.
describe('Layout — NavLink/Link under react-router-dom', () => {
  it('includes the cluster name in the document title and restores the host title on unmount', () => {
    document.title = 'Host application'
    const { unmount } = renderLayout('/')

    expect(document.title).toBe('Kyber: kyber-test')

    unmount()
    expect(document.title).toBe('Host application')
  })

  it('falls back to Kyber when the cluster name is empty', () => {
    const { unmount } = renderLayout('/', undefined, { ...mockCluster, name: '' })

    expect(document.title).toBe('Kyber')
    unmount()
  })

  it('renders all nav destinations as links with correct hrefs', () => {
    renderLayout('/')
    // Each nav item renders in both the desktop sidebar and the mobile bottom
    // bar, so destinations appear twice. Assert the href on the first match.
    for (const [name, href] of [
      [/dashboard/i, '/'],
      [/machines/i, '/machines'],
      [/agents/i, '/agents'],
      [/settings/i, '/settings'],
    ] as const) {
      const link = screen.getAllByRole('link', { name })[0]
      expect(link).toHaveAttribute('href', href)
    }
    expect(screen.queryByRole('link', { name: /^metrics$/i })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /^logs$/i })).not.toBeInTheDocument()
  })

  it('marks the current route active via the isActive render-prop', () => {
    renderLayout('/machines')
    const machines = screen.getAllByRole('link', { name: /machines/i })[0]
    // react-router sets aria-current="page" on the active NavLink, and the
    // render-prop applies the accent class. Both must hold under v7.
    expect(machines).toHaveAttribute('aria-current', 'page')
    expect(machines.className).toContain('text-accent')
  })

  it('honors the `end` prop so Dashboard ("/") is not active on a sub-route', () => {
    // The Dashboard link uses end={true}. On /machines it must NOT be active —
    // this is exactly the NavLink `end` semantics that must survive the bump.
    renderLayout('/machines')
    const fleet = screen.getAllByRole('link', { name: /dashboard/i })[0]
    expect(fleet).not.toHaveAttribute('aria-current', 'page')
    expect(fleet.className).toContain('text-text-muted')
  })

  it('marks Dashboard active at the index route', () => {
    renderLayout('/')
    const fleet = screen.getAllByRole('link', { name: /dashboard/i })[0]
    expect(fleet).toHaveAttribute('aria-current', 'page')
    expect(fleet.className).toContain('text-accent')
  })

  it('renders a back-to-host Link with the host-supplied href when backTo is set', () => {
    renderLayout('/agents', { href: '/clusters', label: 'Clusters' })
    const back = screen.getAllByTestId('back-to-host')[0]
    expect(back.tagName).toBe('A')
    expect(back).toHaveAttribute('href', '/clusters')
  })

  it('renders no back-to-host affordance in embedded mode (no backTo)', () => {
    renderLayout('/agents')
    expect(screen.queryByTestId('back-to-host')).toBeNull()
  })

  it('lets the mobile cluster identifier shrink in embedded and hosted headers', () => {
    for (const backTo of [undefined, { href: '/clusters', label: 'Clusters' }]) {
      const { unmount } = renderLayout('/agents', backTo)
      const header = screen.getByRole('banner')
      const cluster = header.querySelector('[data-testid="cluster-identifier"]')

      expect(cluster).not.toBeNull()
      expect(cluster).toHaveClass('min-w-0', 'flex-1')
      expect(cluster?.firstElementChild).toHaveClass('min-w-0', 'truncate')
      unmount()
    }
  })
})

// Opened from an agent's Telegram "Console" button the app's own navigation is
// left out: Telegram supplies the frame and the page is one agent.
describe('Layout — chromeless', () => {
  it('shows the shell by default and tells pages so', () => {
    renderLayout('/agents/han')
    expect(screen.getByRole('banner')).toBeInTheDocument()
    expect(screen.getAllByRole('navigation').length).toBe(2)
    expect(screen.getByTestId('chromeless')).toHaveTextContent('false')
    expect(screen.getByRole('main').className).toContain('pb-20')
  })

  it('hides the top bar, the bottom tabs and the sidebar, and keeps the page', () => {
    renderLayout('/agents/han', { href: '/clusters', label: 'Clusters' }, mockCluster, true)
    expect(screen.queryByRole('banner')).not.toBeInTheDocument()
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /dashboard/i })).not.toBeInTheDocument()
    expect(screen.queryByTestId('back-to-host')).not.toBeInTheDocument()
    expect(screen.queryByTestId('cluster-identifier')).not.toBeInTheDocument()
    expect(screen.getByText('page content')).toBeInTheDocument()
    expect(screen.getByTestId('chromeless')).toHaveTextContent('true')
    // No bottom tabs to clear.
    expect(screen.getByRole('main').className).not.toContain('pb-20')
  })

  it('brings the bars back off the agent pages, so a Telegram open is never stranded', () => {
    renderLayout('/settings/logs', undefined, mockCluster, true)
    expect(screen.getByRole('banner')).toBeInTheDocument()
    expect(screen.getAllByRole('navigation').length).toBe(2)
    expect(screen.getByTestId('chromeless')).toHaveTextContent('false')
  })

  it('still sets the document title', () => {
    const { unmount } = renderLayout('/agents/han', undefined, mockCluster, true)
    expect(document.title).toBe('Kyber: kyber-test')
    unmount()
  })
})
