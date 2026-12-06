/**
 * The saved tab_view_state must remember hamburger visibility toggles and the
 * selected tab. Regression: the save used the file-only activeTab, so a focused
 * terminal/settings tab was forgotten and F5 appeared to "lose" the terminals.
 */
import { test, expect, seed, installBackend } from './fixtures.js'

interface SavedLayoutTab { id: number; type?: string; name: string; url?: string }
interface SavedState {
  data: {
    layout: { main: { tabs: SavedLayoutTab[]; selected_tab?: number }; focused_tab_id?: number }
    visible: Record<string, boolean>
  }
}

test('F5 restores visible toggles and the focused terminal tab', async ({ page }) => {
  await seed(page, 'authed')
  await page.addInitScript(() => {
    sessionStorage.setItem('wede_terminals', JSON.stringify([{ id: 1, name: 'Term 01' }]))
  })

  let initData: SavedState | null = null
  let lastSave: SavedState | null = null
  page.on('request', (req) => {
    if (req.method() === 'PUT' && req.url().includes('/tab_sessions/')) {
      lastSave = req.postDataJSON() as SavedState
      initData = lastSave
    }
  })

  // Re-install the mock with a collab init that returns the latest saved state.
  await page.unroute('**/*')
  await installBackend(page, {
    collab: (ws) => {
      ws.onMessage(() => {})
      ws.send(JSON.stringify({ type: 'init', id: 'me', visibleTabTypes: { files: 'choose', terminals: 'choose' }, members: [], data: initData }))
    },
  })
  await page.route('**/api/terminal/sessions**', (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sessions: ['term-1'] }) }),
  )

  await page.goto('/')
  await expect(page.getByText('README.md')).toBeVisible()
  await page.waitForTimeout(400)

  const terminals = page.getByRole('menuitemcheckbox', { name: 'Terminals' })
  await expect(terminals).toHaveAttribute('aria-checked', 'false')
  await terminals.click()
  await expect(terminals).toHaveAttribute('aria-checked', 'true')

  await expect.poll(() => lastSave?.data.visible.terminals).toBe(true)
  const saved = lastSave as SavedState | null
  const termTab = saved?.data.layout.main.tabs.find((t) => t.type === 'term')
  expect(termTab).toBeTruthy()
  expect(saved?.data.layout.focused_tab_id).toBe(termTab?.id)

  await page.reload()
  await expect(terminals).toHaveAttribute('aria-checked', 'true')
  await expect(page.locator('.xterm').first()).toBeVisible()
})

test('F5 restores a web tab URL and keeps it focused', async ({ page }) => {
  await seed(page, 'authed')
  const url = 'https://example.test/dashboard'
  const initData: SavedState = {
    data: {
      layout: {
        main: { tabs: [{ id: 1, type: 'web', name: 'browser:7', url }], selected_tab: 1 },
        focused_tab_id: 1,
      },
      visible: { web: true },
    },
  }
  let lastSave: SavedState | null = null
  page.on('request', (req) => {
    if (req.method() === 'PUT' && req.url().includes('/tab_sessions/')) {
      lastSave = req.postDataJSON() as SavedState
    }
  })

  await page.unroute('**/*')
  await installBackend(page, {
    collab: (ws) => {
      ws.onMessage(() => {})
      ws.send(JSON.stringify({ type: 'init', id: 'me', visibleTabTypes: { web: 'choose' }, members: [], data: initData }))
    },
  })
  await page.route('https://example.test/**', (route) =>
    route.fulfill({ status: 200, contentType: 'text/html', body: '<h1>ok</h1>' }),
  )

  await page.goto('/')
  await expect(page.locator('iframe[title="Browser"]')).toHaveAttribute('src', url)
  await expect(page.getByPlaceholder('Enter URL (e.g. localhost:3000)')).toHaveValue(url)
  await expect.poll(() => lastSave?.data.layout.main.tabs.find((t) => t.type === 'web')?.url).toBe(url)
})
