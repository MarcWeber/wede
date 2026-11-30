import { test, expect, seed } from './fixtures.js'

test('PDF renders in the embedded pdf.js viewer by default', async ({ wede }) => {
  await seed(wede.page, 'authed')
  await wede.page.goto('/')

  await wede.page.getByText('doc.pdf', { exact: true }).click()

  await expect(wede.page.locator('canvas[aria-label="PDF page 1"]')).toBeVisible()
})

test('PDF zoom, page, and search controls expand on demand', async ({ wede }) => {
  await seed(wede.page, 'authed')
  await wede.page.setViewportSize({ width: 375, height: 812 })
  await wede.page.goto('/')
  await wede.page.getByText('doc.pdf', { exact: true }).click()
  await expect(wede.page.locator('canvas[aria-label="PDF page 1"]')).toBeVisible()

  const zoomToggle = wede.page.getByRole('button', { name: 'PDF zoom: Fit width' })
  await expect(zoomToggle).toBeVisible()
  await expect(wede.page.getByRole('group', { name: 'PDF zoom options' })).toHaveCount(0)
  await zoomToggle.click()
  const zoomSelect = wede.page.getByRole('combobox', { name: 'PDF zoom level' })
  await expect(zoomSelect).toBeVisible()
  await expect(zoomToggle).toHaveAttribute('aria-pressed', 'true')
  await zoomSelect.selectOption('1')
  await expect(wede.page.getByRole('button', { name: 'PDF zoom: Fit page' })).toBeVisible()

  const pageSelect = wede.page.getByRole('combobox', { name: 'PDF page number' })
  await expect(pageSelect).toBeVisible()
  await expect(pageSelect).toHaveValue('1')
  await expect(wede.page.getByText('/ 1', { exact: true })).toBeVisible()

  await wede.page.getByRole('button', { name: 'Open PDF search' }).click()
  const searchToggle = wede.page.getByRole('button', { name: 'Close PDF search' })
  await expect(searchToggle).toHaveAttribute('aria-pressed', 'true')
  await expect(searchToggle.locator('svg')).toHaveAttribute('class', /lucide-search/)
  const searchInput = wede.page.getByRole('searchbox', { name: 'Search PDF text' })
  await expect(searchInput).toBeVisible()
  await searchInput.fill('Hello')
  await searchInput.press('Enter')
  await expect(wede.page.getByText('1 page found')).toBeVisible()
  await expect(wede.page.getByRole('button', { name: 'Previous PDF search result' })).toBeVisible()
  await expect(wede.page.getByRole('button', { name: 'Next PDF search result' })).toBeVisible()

  await wede.page.getByRole('button', { name: 'Expand toolbar to multiple lines' }).click()
  const toolbarToggle = wede.page.getByRole('button', { name: 'Collapse toolbar to one line' })
  await expect(toolbarToggle).toHaveAttribute('aria-pressed', 'true')
})

test('PDF tab-choose mode offers open-here and external-tab choices', async ({ wede }) => {
  await seed(wede.page, 'authed')
  // Per-browser override: ask instead of auto-embedding.
  await wede.page.addInitScript(() => {
    localStorage.setItem('wede_media_view', JSON.stringify({ pdf: 'tab-choose' }))
  })
  await wede.page.goto('/')

  await wede.page.getByText('doc.pdf', { exact: true }).click()

  await expect(wede.page.getByRole('button', { name: 'Open here' })).toBeVisible()
  await expect(wede.page.getByRole('link', { name: 'Open in external tab' })).toBeVisible()

  const headerLink = wede.page.getByTitle('Open in external tab').last()
  await expect(headerLink).toBeVisible()
  await expect(headerLink).toHaveAttribute('href', /\/files\/raw\?path=doc\.pdf&inline=1/)
})
