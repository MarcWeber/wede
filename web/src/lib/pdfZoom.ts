export const PDF_ZOOM_LEVELS = [
  25, 33, 50, 67, 75, 80, 90, 100, 110, 125,
  150, 175, 200, 250, 300, 350, 400, 500, 600, 800,
] as const

export function pdfZoomLabel(index: number): string {
  if (index === 0) return 'Fit width'
  if (index === 1) return 'Fit page'
  const level = PDF_ZOOM_LEVELS[Math.max(0, Math.min(PDF_ZOOM_LEVELS.length - 1, Math.floor(index) - 2))]
  return `${level}%`
}

export function pdfPageScale(index: number, pageWidth: number, pageHeight: number, availableWidth: number, availableHeight: number): number {
  if (index === 0) return availableWidth / pageWidth
  if (index === 1) return Math.min(availableWidth / pageWidth, availableHeight / pageHeight)
  const levelIndex = Math.max(0, Math.min(PDF_ZOOM_LEVELS.length - 1, Math.floor(index) - 2))
  return PDF_ZOOM_LEVELS[levelIndex] / 100
}