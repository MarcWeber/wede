import { readFile } from 'node:fs/promises'
import { resolve, sep } from 'node:path'
import { fileURLToPath } from 'node:url'
import { expect, test, type BrowserContext, type WebSocketRoute } from '@playwright/test'
import { installBackend, seed } from './fixtures.js'

const BASE_URL = `http://localhost:${process.env.E2E_PORT ?? 47351}`
const RR_DIST = resolve(fileURLToPath(new URL('../../vendor/go-rrweb-remote-access/dist/', import.meta.url)))
const RR_PAGE = fileURLToPath(new URL('../../vendor/go-rrweb-remote-access/web/remote-control.html', import.meta.url))

const rrLoader = `(function () {
  var script = document.currentScript;
  if (!script || !script.src) return;
  var here = new URL(script.src, location.href);
  var base = here.pathname.replace(/script\\.js$/, '');
  var mod = new URL(base + 'embed/main.js', here.origin);
  var params = new URLSearchParams(here.search);
  for (var key of ['who', 'tab_id']) {
    var value = params.get(key);
    if (value) mod.searchParams.set(key, value);
  }
  mod.searchParams.set('maskPasswords', '0');
  var tag = document.createElement('script');
  tag.type = 'module';
  tag.src = mod.href;
  (document.head || document.documentElement).appendChild(tag);
})();`

async function installRRControlAssets(context: BrowserContext): Promise<void> {
  const html = await readFile(RR_PAGE, 'utf8')
  const dashboardHtml = html.replace('src="rc/main.js"', 'src="/rrcontrol/rc/main.js"')

  await context.route('**/*', async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname === '/remote-control') {
      await route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body: dashboardHtml })
      return
    }
    const rrcontrolPath = url.pathname.lastIndexOf('/rrcontrol/')
    if (rrcontrolPath < 0) {
      await route.continue()
      return
    }
    const relative = url.pathname.slice(rrcontrolPath + '/rrcontrol/'.length)
    if (relative === 'remote-control') {
      await route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body: html })
      return
    }
    if (relative === 'script.js') {
      await route.fulfill({ status: 200, contentType: 'application/javascript', body: rrLoader })
      return
    }

    const file = resolve(RR_DIST, relative)
    if (!file.startsWith(`${RR_DIST}${sep}`)) {
      await route.fulfill({ status: 404, body: 'not found' })
      return
    }
    try {
      const body = await readFile(file)
      const contentType = file.endsWith('.js') ? 'application/javascript' : 'application/octet-stream'
      await route.fulfill({ status: 200, contentType, body })
    } catch {
      await route.fulfill({ status: 404, body: 'not found' })
    }
  })
}

type ClientInfo = {
  id: string
  tab_id: string
  who: string
  url: string
  title: string
  watching: boolean
  watchers: number
}

type RRClient = {
  socket: WebSocketRoute
  info: ClientInfo | null
  canvasPresent: boolean
  canvasActive: boolean
}
type RRSupport = { socket: WebSocketRoute; target: string | null; pending: string | null }
type RelayMessage = Record<string, unknown> & { type: string }

function parseMessage(message: string | Buffer): RelayMessage | null {
  try {
    const parsed: unknown = JSON.parse(typeof message === 'string' ? message : message.toString())
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
    const candidate = parsed as Record<string, unknown>
    return typeof candidate.type === 'string' ? (candidate as RelayMessage) : null
  } catch {
    return null
  }
}

function send(socket: WebSocketRoute, message: unknown): void {
  socket.send(JSON.stringify(message))
}

class RRRelay {
  private clients = new Map<string, RRClient>()
  private supports = new Set<RRSupport>()
  readonly controls: RelayMessage[] = []
  private canvasMode = 'opt-in'

  route = (socket: WebSocketRoute): void => {
    const url = new URL(socket.url())
    const role = url.searchParams.get('role')
    if (role === 'client') this.routeClient(socket, url)
    if (role === 'support') this.routeSupport(socket)
  }

  private routeClient(socket: WebSocketRoute, url: URL): void {
    const id = url.searchParams.get('tab_id') || url.searchParams.get('id') || 'client-tab'
    const client: RRClient = { socket, info: null, canvasPresent: false, canvasActive: false }
    this.clients.set(id, client)
    send(socket, { type: 'identity', id })

    socket.onMessage((raw) => {
      const message = parseMessage(raw)
      if (!message) return
      if (message.type === 'hello') {
        client.info = {
          id,
          tab_id: id,
          who: typeof message.who === 'string' ? message.who : '',
          url: typeof message.url === 'string' ? message.url : '',
          title: typeof message.title === 'string' ? message.title : '',
          watching: false,
          watchers: 0,
        }
        this.broadcastList()
      } else if (message.type === 'invite-response') {
        for (const support of this.supports) {
          if (support.pending !== id) continue
          support.pending = null
          if (message.accepted === true) this.attach(support, client)
          else send(support.socket, { type: 'watch-denied', reason: 'declined by visitor' })
        }
      } else if (message.type === 'rrweb') {
        for (const support of this.supports) {
          if (support.target === id) send(support.socket, { type: 'rrweb', event: message.event })
        }
      } else if (message.type === 'control-result') {
        for (const support of this.supports) {
          if (support.target === id) send(support.socket, { type: 'control-result', result: message.result })
        }
      } else if (message.type === 'canvas-present') {
        client.canvasPresent = message.present === true
        this.broadcastCanvas(client)
      }
    })

    socket.onClose(() => {
      if (this.clients.get(id) === client) this.clients.delete(id)
      this.broadcastList()
    })
  }

  private routeSupport(socket: WebSocketRoute): void {
    const support: RRSupport = { socket, target: null, pending: null }
    this.supports.add(support)
    socket.onMessage((raw) => {
      const message = parseMessage(raw)
      if (!message) return
      if (message.type === 'list-request') {
        this.sendList(support)
      } else if (message.type === 'watch') {
        const client = this.clients.get(String(message.target))
        if (!client?.info) {
          send(socket, { type: 'watch-denied', reason: 'page is gone' })
          return
        }
        support.pending = client.info.id
        send(socket, { type: 'watch-pending' })
        send(client.socket, { type: 'watch-request' })
      } else if (message.type === 'unwatch') {
        support.target = null
      } else if (message.type === 'stats-request' && support.target) {
        send(socket, {
          type: 'stats', target: support.target, events: 0, payload: 0,
          pageUp: 0, pageDown: 0, viewerUp: 0, viewerDown: 0, compressed: false,
        })
      } else if (message.type === 'control' && support.target) {
        this.controls.push(message)
        const client = this.clients.get(support.target)
        if (client) send(client.socket, { type: 'control', control: message.control })
      } else if (message.type === 'canvas' && support.target) {
        const client = this.clients.get(support.target)
        if (!client) return
        client.canvasActive = message.active === true
        send(client.socket, { type: 'canvas', active: client.canvasActive })
        this.broadcastCanvas(client)
      } else if (message.type === 'canvas-config' && support.target) {
        const client = this.clients.get(support.target)
        if (!client) return
        send(client.socket, {
          type: 'canvas-config',
          divisor: typeof message.divisor === 'number' ? message.divisor : 2,
          webpQuality: typeof message.webpQuality === 'number' ? message.webpQuality : 0.6,
        })
      }
    })
    socket.onClose(() => this.supports.delete(support))
  }

  private attach(support: RRSupport, client: RRClient): void {
    if (!client.info) return
    support.target = client.info.id
    client.info.watching = true
    client.info.watchers = 1
    client.canvasActive = this.canvasMode === 'always' || this.canvasMode === 'opt-out'
    send(client.socket, {
      type: 'watch-start',
      id: client.info.id,
      canControl: true,
      canvasActive: client.canvasActive,
    })
    send(support.socket, {
      type: 'watch-started',
      target: client.info.id,
      canControl: true,
      canvasMode: this.canvasMode,
      canvasActive: client.canvasActive,
      canvasPresent: client.canvasPresent,
      canvasToggle: this.canvasMode === 'opt-in' || this.canvasMode === 'opt-out',
      who: client.info.who,
      url: client.info.url,
      title: client.info.title,
    })
    this.broadcastList()
  }

  private broadcastCanvas(client: RRClient): void {
    if (!client.info) return
    for (const support of this.supports) {
      if (support.target !== client.info.id) continue
      send(support.socket, {
        type: 'canvas-state',
        target: client.info.id,
        mode: this.canvasMode,
        active: client.canvasActive,
        present: client.canvasPresent,
        toggle: this.canvasMode === 'opt-in' || this.canvasMode === 'opt-out',
      })
    }
  }

  private sendList(support: RRSupport): void {
    send(support.socket, {
      type: 'list',
      clients: [...this.clients.values()].flatMap((client) => client.info ? [client.info] : []),
    })
  }

  private broadcastList(): void {
    for (const support of this.supports) this.sendList(support)
  }
}

test('a teacher can watch a signed-out page and see its form inputs', async ({ browser, page }) => {
  const relay = new RRRelay()
  const teacherContext = page.context()
  const anonymousContext = await browser.newContext({
    baseURL: BASE_URL,
    viewport: { width: 390, height: 844 },
    serviceWorkers: 'block',
  })

  try {
    await installRRControlAssets(teacherContext)
    await installRRControlAssets(anonymousContext)
    await teacherContext.routeWebSocket(/\/rrcontrol\/ws(?:\?.*)?$/, relay.route)
    await anonymousContext.routeWebSocket(/\/rrcontrol\/ws(?:\?.*)?$/, relay.route)
    await installBackend(page, { teacher: true, rrcontrol: 'ask', websocket: relay.route })
    await seed(page, 'themed')
    await page.addInitScript(() => {
      localStorage.setItem('wede_token', 'wede_session_token_abc')
      localStorage.setItem('wede_username', 'teacher')
      localStorage.setItem('wede_role', 'owner')
      localStorage.setItem('wede_teacher', '1')
    })

    await page.setViewportSize({ width: 390, height: 844 })
    await page.goto('/')
    await expect(page.getByText('README.md')).toBeVisible()

    const popupPromise = page.waitForEvent('popup')
    await page.getByTitle('Menu').click()
    await page.getByRole('menuitem', { name: 'RR Control' }).click()
    const controlPage = await popupPromise
    await expect(controlPage).toHaveURL(/\/remote-control$/)
    await expect(controlPage).toHaveTitle('Remote Control — rrweb')
    await expect(controlPage.locator('#conn-state')).toHaveText('connected')

    const anonymousPage = await anonymousContext.newPage()
    await installBackend(anonymousPage, { rrcontrol: 'ask', websocket: relay.route })
    await seed(anonymousPage, 'themed')
    await anonymousPage.goto('/')
    await expect(anonymousPage.getByPlaceholder('Enter password')).toBeVisible()
    expect(await anonymousPage.evaluate(() => localStorage.getItem('wede_token'))).toBeNull()

    await expect.poll(() => anonymousPage.evaluate(() =>
      (window as Window & { rrwebRemoteAccess?: { tabID?: string } }).rrwebRemoteAccess?.tabID || '',
    )).not.toBe('')
    await expect.poll(() => anonymousPage.evaluate(() =>
      (window as Window & { rrwebRemoteAccess?: { who?: string } }).rrwebRemoteAccess?.who || '',
    )).toMatch(/^anonymous-/)
    const guestTabID = await anonymousPage.evaluate(() =>
      (window as Window & { rrwebRemoteAccess?: { tabID?: string } }).rrwebRemoteAccess?.tabID || '',
    )
    const guestClient = controlPage.locator(`.client[data-id="${guestTabID}"]`)
    await expect(guestClient).toHaveCount(1)
    await guestClient.click()
    await expect(anonymousPage.locator('#rrw-invite')).toBeVisible()
    await anonymousPage.locator('#rrw-invite').getByRole('button', { name: 'Allow' }).click()

    const replay = controlPage.frameLocator('.viewer iframe')
    await expect(replay.getByPlaceholder('Your name')).toBeVisible()
    await expect(replay.getByPlaceholder('Enter password')).toBeVisible()
    await expect(replay.locator('.animate-fade-in')).toHaveCSS('opacity', '1')
    await expect(replay.locator('body')).not.toBeEmpty()

    // The viewer can scale the whole replay wrapper without changing the
    // iframe's recorded viewport, so control coordinates remain target-space.
    const viewZoom = controlPage.locator('#view-zoom')
    const zoomWrapper = controlPage.locator('.viewer > .replayer-wrapper')
    await expect(viewZoom).toHaveValue('1')
    const zoomOptions = await viewZoom.locator('option').evaluateAll((options) => options.map((option) => (option as HTMLOptionElement).value))
    expect(zoomOptions).toEqual(['fit', '0.25', '0.5', '0.75', '0.8', '0.9', '0.95', '1', '1.25', '1.5', '2'])
    await viewZoom.selectOption('0.5')
    await expect.poll(() => zoomWrapper.evaluate((el) => (el as HTMLElement).style.zoom)).toBe('0.5')
    await viewZoom.selectOption('0.8')
    await expect.poll(() => zoomWrapper.evaluate((el) => (el as HTMLElement).style.zoom)).toBe('0.8')
    await viewZoom.selectOption('fit')
    await expect.poll(() => zoomWrapper.evaluate((el) => Number.parseFloat((el as HTMLElement).style.zoom) > 0)).toBe(true)
    await viewZoom.selectOption('1')
    await expect.poll(() => zoomWrapper.evaluate((el) => (el as HTMLElement).style.zoom)).toBe('1')

    // Pointer moves must be forwarded while a button is held, otherwise
    // pointer-gesture drag handlers on the real page never see movement.
    await anonymousPage.evaluate(() => {
      const w = window as Window & { __rrwMoveCount?: number }
      w.__rrwMoveCount = 0
      window.addEventListener('pointermove', () => { w.__rrwMoveCount = (w.__rrwMoveCount ?? 0) + 1 }, true)
    })
    const pointerInit = {
      bubbles: true, cancelable: true, composed: true,
      pointerId: 1, pointerType: 'mouse', isPrimary: true,
      button: 0, buttons: 1, clientX: 40, clientY: 40,
    }
    await replay.locator('body').dispatchEvent('pointerdown', pointerInit)
    await replay.locator('body').dispatchEvent('pointermove', { ...pointerInit, clientX: 64, clientY: 64 })
    await replay.locator('body').dispatchEvent('pointerup', { ...pointerInit, buttons: 0, clientX: 64, clientY: 64 })
    await expect.poll(() => anonymousPage.evaluate(() =>
      (window as Window & { __rrwMoveCount?: number }).__rrwMoveCount ?? 0,
    )).toBeGreaterThan(0)

    // focus/blur do not bubble; the viewer must capture them or the real page
    // never focuses the same field.
    await replay.getByPlaceholder('Your name').evaluate((el) => (el as HTMLElement).focus())
    await expect(anonymousPage.getByPlaceholder('Your name')).toBeFocused()
    await replay.getByPlaceholder('Enter password').evaluate((el) => (el as HTMLElement).focus())
    await expect(anonymousPage.getByPlaceholder('Enter password')).toBeFocused()

    // Browser shortcuts must not act on the viewer while the replay surface has
    // focus. Ctrl-U would otherwise open view-source instead of reaching the
    // terminal as ^U.
    await anonymousPage.evaluate(() => {
      const w = window as Window & { __rrwCtrlU?: number }
      w.__rrwCtrlU = 0
      window.addEventListener('keydown', (e) => {
        if (e.key === 'u' && e.ctrlKey) w.__rrwCtrlU = (w.__rrwCtrlU ?? 0) + 1
      }, true)
    })
    const ctrlUPrevented = await replay.getByPlaceholder('Enter password').evaluate((el) => {
      const event = new KeyboardEvent('keydown', {
        key: 'u', code: 'KeyU', keyCode: 85, ctrlKey: true, bubbles: true, cancelable: true, composed: true,
      })
      el.dispatchEvent(event)
      return event.defaultPrevented
    })
    expect(ctrlUPrevented).toBe(true)
    await expect.poll(() => anonymousPage.evaluate(() =>
      (window as Window & { __rrwCtrlU?: number }).__rrwCtrlU ?? 0,
    )).toBeGreaterThan(0)

    // Type one character at a time (like a person). rrweb masks password
    // values by default; between keystrokes the masked value is replayed into
    // the mirror and would be echoed back to the real page, corrupting the
    // password. Typing the whole value at once would hide that bug.
    const typedPassword = 'secret123'
    for (const char of typedPassword) {
      await replay.getByPlaceholder('Enter password').evaluate((el, ch) => {
        const input = el as HTMLInputElement
        const descriptor = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')
        descriptor?.set?.call(input, input.value + ch)
        input.dispatchEvent(new Event('input', { bubbles: true, composed: true }))
      }, char)
      await anonymousPage.waitForTimeout(60)
    }
    await expect(replay.getByPlaceholder('Enter password')).toHaveValue(typedPassword)
    await expect(anonymousPage.getByPlaceholder('Enter password')).toHaveValue(typedPassword)
    await expect(anonymousPage.getByRole('button', { name: 'Sign In' })).toBeEnabled()

    // The eye toggle is a plain React onClick; the mirror must be able to read
    // the real password for it to show, and the type change must reach the
    // mirror as an rrweb attribute mutation.
    const mirrorPassword = replay.getByPlaceholder('Enter password')
    await mirrorPassword.locator('xpath=following-sibling::button').click()
    await expect(anonymousPage.getByPlaceholder('Enter password')).toHaveAttribute('type', 'text')
    await expect(mirrorPassword).toHaveAttribute('type', 'text')

    // Untrusted Enter does not perform implicit form submission; the control
    // path has to requestSubmit() itself.
    await anonymousPage.evaluate(() => {
      const w = window as Window & { __rrwSubmits?: number }
      w.__rrwSubmits = 0
      const password = document.querySelector('input[placeholder="Enter password"]')
      password?.closest('form')?.addEventListener('submit', (e) => {
        e.preventDefault()
        e.stopPropagation()
        w.__rrwSubmits = (w.__rrwSubmits ?? 0) + 1
      })
    })
    await replay.getByPlaceholder('Enter password').dispatchEvent('keydown', {
      key: 'Enter', code: 'Enter', keyCode: 13, which: 13, bubbles: true, cancelable: true,
    })
    await expect.poll(() => anonymousPage.evaluate(() =>
      (window as Window & { __rrwSubmits?: number }).__rrwSubmits ?? 0,
    )).toBeGreaterThan(0)

    // Replaying the target's own scroll must not be mistaken for the viewer
    // scrolling: sending it back creates an echo that fights the target.
    await anonymousPage.evaluate(() => {
      const scroller = document.createElement('div')
      scroller.id = 'rrw-scroll-test'
      scroller.style.cssText = 'position:fixed;left:0;top:0;width:120px;height:120px;overflow:auto;z-index:9999'
      const content = document.createElement('div')
      content.style.height = '1200px'
      scroller.appendChild(content)
      document.body.appendChild(scroller)
    })
    const targetScroller = replay.locator('#rrw-scroll-test')
    await expect(targetScroller).toBeVisible()
    relay.controls.length = 0
    await anonymousPage.evaluate(() => {
      const scroller = document.getElementById('rrw-scroll-test')
      if (scroller) scroller.scrollTop = 300
    })
    await expect.poll(() => anonymousPage.evaluate(() =>
      document.getElementById('rrw-scroll-test')?.scrollTop ?? 0,
    )).toBe(300)
    await anonymousPage.waitForTimeout(600)
    expect(relay.controls.filter((message) =>
      (message.control as { kind?: string } | undefined)?.kind === 'scroll',
    )).toHaveLength(0)

    // A deliberate scroll in the mirror still controls the real page.
    await targetScroller.evaluate((el) => { el.scrollTop = 600 })
    await expect.poll(() => anonymousPage.evaluate(() =>
      document.getElementById('rrw-scroll-test')?.scrollTop ?? 0,
    )).toBe(600)

    // A canvas that is not shared must surface an obvious enable button instead
    // of a hidden checkbox. Enabling it restarts the live recorder with canvas
    // sampling, so the mirror eventually contains the real pixels.
    await anonymousPage.evaluate(() => {
      const canvas = document.createElement('canvas')
      canvas.id = 'rrw-canvas-test'
      canvas.width = 80
      canvas.height = 40
      canvas.style.cssText = 'position:fixed;right:0;bottom:0;width:80px;height:40px;z-index:9999'
      document.body.appendChild(canvas)
      const ctx = canvas.getContext('2d')
      if (ctx) {
        ctx.fillStyle = '#e11d48'
        ctx.fillRect(0, 0, canvas.width, canvas.height)
      }
    })
    const canvasButton = controlPage.locator('#canvas-toggle')
    await expect(canvasButton).toBeVisible({ timeout: 5000 })
    await expect(canvasButton).toHaveText('Enable canvas')
    await expect(canvasButton).toHaveClass(/canvas-cta/)
    await canvasButton.click()
    await expect(canvasButton).toHaveText('Disable canvas')
    const canvasMenuBtn = controlPage.locator('#canvas-menu-btn')
    const canvasOpts = controlPage.locator('#canvas-opts')
    await expect(canvasMenuBtn).toBeVisible()
    await expect(canvasOpts).toBeHidden()
    await canvasMenuBtn.click()
    await expect(canvasOpts).toBeVisible()
    await expect(controlPage.locator('#canvas-divisor')).toHaveValue('2')
    await expect(controlPage.locator('#canvas-webp-value')).toHaveText('0.60')
    await controlPage.locator('#canvas-divisor').selectOption('4')
    await expect(controlPage.locator('#canvas-divisor')).toHaveValue('4')
    await controlPage.locator('#canvas-webp').fill('0.8')
    await expect(controlPage.locator('#canvas-webp-value')).toHaveText('0.80')
    await expect(anonymousPage.locator('.rrw-block').last()).toContainText('canvas/PDF shared')
    const replayCanvas = replay.locator('#rrw-canvas-test')
    await expect(replayCanvas).toBeVisible()
    await expect.poll(async () => replayCanvas.evaluate((node) => {
      const canvas = node as HTMLCanvasElement
      const ctx = canvas.getContext('2d')
      if (!ctx) return ''
      const pixel = ctx.getImageData(Math.floor(canvas.width / 2), Math.floor(canvas.height / 2), 1, 1).data
      return pixel[0] > 200 && pixel[1] < 60 && pixel[2] < 100 ? 'red' : `${pixel[0]},${pixel[1]},${pixel[2]}`
    }), { timeout: 8000 }).toBe('red')

    const holdOpenMs = Number.parseInt(process.env.E2E_HOLD_OPEN_MS ?? '', 10)
    if (Number.isFinite(holdOpenMs) && holdOpenMs > 0) {
      await page.waitForTimeout(holdOpenMs)
    }
  } finally {
    await anonymousContext.close()
  }
})