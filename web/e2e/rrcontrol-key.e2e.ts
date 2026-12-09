import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { expect, test } from '@playwright/test'

const RR_LIVE = resolve(fileURLToPath(new URL('../../vendor/go-rrweb-remote-access/dist/embed/live.js', import.meta.url)))
const XTERM_JS = resolve(fileURLToPath(new URL('../node_modules/@xterm/xterm/lib/xterm.js', import.meta.url)))
const XTERM_CSS = resolve(fileURLToPath(new URL('../node_modules/@xterm/xterm/css/xterm.css', import.meta.url)))

test('remote key control forwards keys to xterm', async ({ page }) => {
  await page.route('**/rrcontrol/target', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'text/html; charset=utf-8',
      body: '<!doctype html><html><body><div id="term"></div></body></html>',
    }),
  )
  await page.route('**/rrcontrol/embed/live.js', (route) =>
    route.fulfill({ status: 200, contentType: 'application/javascript', path: RR_LIVE }),
  )

  await page.goto('/rrcontrol/target')
  await page.addStyleTag({ path: XTERM_CSS })
  await page.addScriptTag({ path: XTERM_JS })

  const received = await page.evaluate(async () => {
    interface Xterm {
      open(element: HTMLElement): void
      focus(): void
      onData(callback: (value: string) => void): void
    }
    interface LiveModule {
      applyControl(control: Record<string, unknown>): unknown
    }
    type XtermConstructor = new (options: { cols: number; rows: number }) => Xterm

    const liveModule = '/rrcontrol/embed/live.js'
    const live = await import(/* @vite-ignore */ liveModule) as LiveModule
    const Term = (window as unknown as { Terminal: XtermConstructor }).Terminal
    const term = new Term({ cols: 20, rows: 5 })
    const host = document.getElementById('term')
    if (!host) throw new Error('missing terminal host')
    term.open(host)
    term.focus()

    const data: string[] = []
    term.onData((value: string) => data.push(value))
    live.applyControl({ kind: 'key', key: ' ', code: 'Space', keyCode: 32 })
    live.applyControl({ kind: 'key', key: 'a', code: 'KeyA', keyCode: 65 })
    live.applyControl({ kind: 'key', key: 'Enter', code: 'Enter', keyCode: 13 })
    live.applyControl({ kind: 'key', key: 'Backspace', code: 'Backspace', keyCode: 8 })
    live.applyControl({ kind: 'key', key: 'ArrowUp', code: 'ArrowUp', keyCode: 38 })
    live.applyControl({ kind: 'key', key: 'c', code: 'KeyC', keyCode: 67, ctrlKey: true })
    const screen = host.querySelector('.xterm-screen') as HTMLElement | null
    if (!screen) throw new Error('missing xterm screen')
    screen.tabIndex = 0
    screen.focus()
    live.applyControl({ kind: 'key', key: 'b', code: 'KeyB', keyCode: 66 })
    await new Promise((resolve) => setTimeout(resolve, 0))
    return data
  })

  expect(received).toEqual([' ', 'a', '\r', '\x7f', '\x1b[A', '\x03', 'b'])
})
