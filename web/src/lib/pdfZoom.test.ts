import { describe, expect, it } from 'vitest'
import { PDF_ZOOM_LEVELS, pdfPageScale, pdfZoomLabel } from './pdfZoom'

describe('PDF zoom presets', () => {
  it('reserves the first two slider stops for fit-width and fit-page', () => {
    expect(pdfZoomLabel(0)).toBe('Fit width')
    expect(pdfPageScale(0, 600, 800, 300, 500)).toBe(0.5)
    expect(pdfZoomLabel(1)).toBe('Fit page')
    expect(pdfPageScale(1, 600, 800, 300, 500)).toBe(0.5)
    expect(pdfPageScale(1, 600, 800, 300, 300)).toBeCloseTo(0.375)
  })

  it('provides twenty discrete percentage stops', () => {
    expect(PDF_ZOOM_LEVELS).toHaveLength(20)
    expect(pdfZoomLabel(2)).toBe('25%')
    expect(pdfZoomLabel(PDF_ZOOM_LEVELS.length + 1)).toBe('800%')
    expect(pdfPageScale(9, 600, 800, 300, 500)).toBe(1)
  })
})