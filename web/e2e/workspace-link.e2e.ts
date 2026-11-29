import { test as bare, expect } from '@playwright/test'
import { installBackend, ROOT, seed, watchForCrashes } from './fixtures.js'

bare('token login opens the workspace named in the link', async ({ page }) => {
  await installBackend(page)
  const sessionCreates: { template: string; name?: string }[] = []
  const authCalls: string[] = []
  const sessionListAuth: string[] = []
  let sessions: { id: string; name: string; template: string; root: string }[] = []

  await page.route('**/api/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.pathname === '/api/auth/login' && request.method() === 'POST') {
      authCalls.push(`login:${(request.postDataJSON() as { username?: string }).username || ''}`)
      return route.fulfill({
        contentType: 'application/json',
        body: JSON.stringify({ token: 'token-link-session', username: 'link-user', role: 'editor' }),
      })
    }
    if (url.pathname === '/api/auth/logout' && request.method() === 'DELETE') {
      authCalls.push(`logout:${request.headers().authorization || ''}`)
      return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ ok: true }) })
    }
    if (url.pathname === '/api/sessions' && request.method() === 'GET') {
      sessionListAuth.push(request.headers().authorization || '')
      return route.fulfill({
        contentType: 'application/json',
        body: JSON.stringify({
          sessions,
          templates: [{ name: 'project', path: ROOT, timeout_secs: 0 }],
        }),
      })
    }
    if (url.pathname === '/api/sessions' && request.method() === 'POST') {
      const body = request.postDataJSON() as { template: string; name?: string }
      sessionCreates.push(body)
      const session = { id: 'ws_project', name: 'project', template: body.template, root: ROOT }
      sessions = [session]
      return route.fulfill({
        status: 201,
        contentType: 'application/json',
        body: JSON.stringify(session),
      })
    }
    return route.fallback()
  })

  await seed(page, 'authed')
  await page.addInitScript(() => {
    localStorage.setItem('wede_token', 'old-session-token')
    localStorage.setItem('wede_username', 'old-user')
  })
  const { pageErrors } = watchForCrashes(page)
  await page.goto('/?login_token=one-time&workspace=project:group-a&user=link-user')

  await expect(page.getByText('README.md')).toBeVisible()
  expect(authCalls).toEqual(['logout:old-session-token', 'login:link-user'])
  expect(sessionListAuth.length).toBeGreaterThan(0)
  expect(sessionListAuth.every((auth) => auth === 'token-link-session')).toBe(true)
  expect(sessionCreates).toEqual([{ template: 'project', name: '' }])
  await expect.poll(() => new URL(page.url()).searchParams.get('workspace')).toBe('ws_project')
  expect(new URL(page.url()).searchParams.get('collab_context')).toBe('group-a')
  expect(pageErrors).toEqual([])
})

bare('token login without a workspace shows the workspace switcher', async ({ page }) => {
  await installBackend(page)
  const loginAttempts: { login_token?: string; username?: string }[] = []
  await page.route('**/api/auth/login', async (route) => {
    const body = route.request().postDataJSON() as { login_token?: string; username?: string }
    loginAttempts.push(body)
    return route.fulfill({
      contentType: 'application/json',
      body: JSON.stringify({ token: 'token-link-session', username: body.username, role: 'editor' }),
    })
  })

  await seed(page, 'authed')
  await page.addInitScript(() => {
    sessionStorage.setItem('wede_active_workspace', 'ws_default')
  })
  await page.goto('/?login_token=one-time&user=link-user')

  await expect(page.getByRole('dialog', { name: 'Choose workspace and tab session' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Workspace & session (link-user)' })).toBeVisible()
  expect(loginAttempts).toEqual([{ login_token: 'one-time', username: 'link-user' }])
  expect(new URL(page.url()).searchParams.has('workspace')).toBe(false)
})