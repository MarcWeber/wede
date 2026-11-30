import { useEffect, useRef, useState, type RefObject } from 'react'
import { GlobalWorkerOptions, getDocument, type PDFDocumentProxy, type RenderTask } from 'pdfjs-dist'
import workerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'
import { ChevronLeft, ChevronRight, Download, Search } from 'lucide-react'
import BreadcrumbsExtraBar from './BreadcrumbsExtraBar'
import { PDF_ZOOM_LEVELS, pdfPageScale, pdfZoomLabel } from '../lib/pdfZoom'

GlobalWorkerOptions.workerSrc = workerUrl

interface PdfViewerProps {
  href: string
  filename?: string
  // Reveal a peer's location: page number, plus a normalized point on that page.
  target?: { page: number; u?: number; v?: number; seq?: number }
}

/**
 * Embedded PDF viewer. Loaded via React.lazy so pdf.js (and its worker) stay in
 * their own chunk and are only downloaded when a PDF is actually shown.
 */
export default function PdfViewer({ href, filename, target }: PdfViewerProps) {
  const scrollRef = useRef<HTMLDivElement | null>(null)
  const searchGenerationRef = useRef(0)
  const [pdf, setPdf] = useState<PDFDocumentProxy | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [pageNumber, setPageNumber] = useState(1)
  const [zoomIndex, setZoomIndex] = useState(0)
  const [zoomExpanded, setZoomExpanded] = useState(false)
  const [searchExpanded, setSearchExpanded] = useState(false)
  const [findText, setFindText] = useState('')
  const [findPages, setFindPages] = useState<number[]>([])
  const [findIndex, setFindIndex] = useState(0)
  const [findStatus, setFindStatus] = useState('')

  useEffect(() => {
    let cancelled = false

    const task = getDocument({ url: href })
    task.promise
      .then((doc) => {
        if (cancelled) return
        setPdf(doc)
        setLoading(false)
      })
      .catch((err: unknown) => {
        if (cancelled) return
        setError(err instanceof Error ? err.message : 'Could not load this PDF')
        setLoading(false)
      })

    return () => {
      cancelled = true
      void task.destroy()
    }
  }, [href])

  useEffect(() => () => { searchGenerationRef.current++ }, [])


  const revealPage = (page: number) => {
    const scroller = scrollRef.current
    const pageEl = scroller?.querySelector<HTMLElement>(`[data-pdf-page="${page}"]`)
    if (!scroller || !pageEl) return
    const sr = scroller.getBoundingClientRect()
    const pr = pageEl.getBoundingClientRect()
    scroller.scrollTo({ top: Math.max(0, scroller.scrollTop + pr.top - sr.top - 8), behavior: 'smooth' })
  }

  const goToPage = (page: number) => {
    if (!pdf) return
    const next = Math.max(1, Math.min(pdf.numPages, page))
    setPageNumber(next)
    requestAnimationFrame(() => revealPage(next))
  }

  useEffect(() => {
    const scroller = scrollRef.current
    if (!pdf || !scroller) return undefined
    let frame = 0
    const updateCurrentPage = () => {
      frame = 0
      const viewport = scroller.getBoundingClientRect()
      let selectedPage = 0
      let closestTop = Number.POSITIVE_INFINITY
      for (const pageEl of scroller.querySelectorAll<HTMLElement>('[data-pdf-page]')) {
        const bounds = pageEl.getBoundingClientRect()
        if (bounds.bottom <= viewport.top || bounds.top >= viewport.bottom) continue
        const distance = Math.abs(bounds.top - viewport.top)
        if (distance < closestTop) {
          closestTop = distance
          selectedPage = Number(pageEl.dataset.pdfPage)
        }
      }
      if (!selectedPage) return
      setPageNumber((current) => current === selectedPage ? current : selectedPage)
    }
    const onScroll = () => {
      if (!frame) frame = requestAnimationFrame(updateCurrentPage)
    }
    scroller.addEventListener('scroll', onScroll, { passive: true })
    frame = requestAnimationFrame(updateCurrentPage)
    return () => {
      scroller.removeEventListener('scroll', onScroll)
      if (frame) cancelAnimationFrame(frame)
    }
  }, [pdf])

  const searchPdf = async () => {
    if (!pdf || !findText.trim()) return
    const request = ++searchGenerationRef.current
    const query = findText.trim().toLocaleLowerCase()
    setFindPages([])
    setFindStatus('Searching…')
    try {
      const matches: number[] = []
      for (let pageNo = 1; pageNo <= pdf.numPages; pageNo++) {
        if (request !== searchGenerationRef.current) return
        const page = await pdf.getPage(pageNo)
        const content = await page.getTextContent()
        const text = content.items.map((item) => ('str' in item ? item.str : '')).join(' ').toLocaleLowerCase()
        if (text.includes(query)) matches.push(pageNo)
      }
      if (request !== searchGenerationRef.current) return
      setFindPages(matches)
      setFindIndex(0)
      setFindStatus(matches.length ? `${matches.length} page${matches.length === 1 ? '' : 's'} found` : 'No matches')
      if (matches.length) goToPage(matches[0])
    } catch {
      if (request === searchGenerationRef.current) setFindStatus('Search failed')
    }
  }

  const moveFind = (direction: -1 | 1) => {
    if (!findPages.length) return
    const next = (findIndex + direction + findPages.length) % findPages.length
    setFindIndex(next)
    goToPage(findPages[next])
  }

  // Reveal a followed/jumped peer's page (and point). Pages render
  // asynchronously, so retry a few frames until the target canvas exists.
  const targetPage = target?.page
  const targetV = target?.v
  const targetSeq = target?.seq
  useEffect(() => {
    if (!pdf || targetPage == null || !Number.isInteger(targetPage) || targetPage < 1) return undefined
    const selectedPage = Math.min(pdf.numPages, targetPage)
    setPageNumber(selectedPage)
    let raf = 0
    let tries = 0
    const reveal = () => {
      const scroller = scrollRef.current
      if (!scroller) return
      const pageEl = scroller.querySelector<HTMLElement>(`[data-pdf-page="${selectedPage}"]`)
      if (!pageEl) {
        if (tries++ < 30) raf = requestAnimationFrame(reveal)
        return
      }
      const sr = scroller.getBoundingClientRect()
      const pr = pageEl.getBoundingClientRect()
      const pageTop = scroller.scrollTop + (pr.top - sr.top)
      const top = targetV != null
        ? pageTop + targetV * pr.height - scroller.clientHeight / 2
        : pageTop - 8
      scroller.scrollTo({ top: Math.max(0, top), behavior: 'smooth' })
    }
    raf = requestAnimationFrame(reveal)
    return () => cancelAnimationFrame(raf)
  }, [pdf, targetPage, targetV, targetSeq])

  const zoomControls = (
    <div className="flex items-center gap-1 shrink-0 text-text-secondary">
      <button
        type="button"
        aria-label={`PDF zoom: ${pdfZoomLabel(zoomIndex)}`}
        aria-expanded={zoomExpanded}
        aria-pressed={zoomExpanded}
        title={`Zoom: ${pdfZoomLabel(zoomIndex)}`}
        onClick={() => setZoomExpanded((expanded) => !expanded)}
        className={`rounded px-1.5 py-0.5 text-[10px] ${zoomExpanded ? 'bg-accent/10 text-accent' : 'text-text-secondary hover:bg-bg-hover'}`}
      >
        {pdfZoomLabel(zoomIndex)}
      </button>
      {zoomExpanded && (
        <div role="group" aria-label="PDF zoom options" className="flex items-center gap-1">
          <label className="flex items-center">
            <span className="sr-only">PDF zoom level</span>
            <select
              value={zoomIndex}
              onChange={(event) => setZoomIndex(Number(event.target.value))}
              aria-label="PDF zoom level"
              className="rounded border border-border bg-bg-primary px-1.5 py-0.5 text-[10px] text-text-primary"
            >
              <option value={0}>Fit width</option>
              <option value={1}>Fit page</option>
              {PDF_ZOOM_LEVELS.map((level, index) => (
                <option key={level} value={index + 2}>{level}%</option>
              ))}
            </select>
          </label>
        </div>
      )}
    </div>
  )
  const pageControls = (
    <div className="flex items-center gap-1 shrink-0 text-text-secondary">
      <label className="flex items-center gap-1">
        <span className="sr-only">PDF page number</span>
        <select
          value={pageNumber}
          disabled={!pdf}
          onChange={(event) => goToPage(Number(event.target.value))}
          aria-label="PDF page number"
          title={`Page ${pageNumber} of ${pdf?.numPages ?? '–'}`}
          className="rounded border border-border bg-bg-primary px-1.5 py-0.5 text-[10px] font-mono text-text-primary disabled:opacity-50"
        >
          {Array.from({ length: pdf?.numPages ?? 1 }, (_, index) => (
            <option key={index + 1} value={index + 1}>{index + 1}</option>
          ))}
        </select>
        <span className="whitespace-nowrap text-[10px]">/ {pdf?.numPages ?? '–'}</span>
      </label>
    </div>
  )
  const searchControl = (
    <div className="flex shrink-0 items-center gap-1">
      <button
        type="button"
        aria-label={searchExpanded ? 'Close PDF search' : 'Open PDF search'}
        aria-expanded={searchExpanded}
        aria-pressed={searchExpanded}
        title="Search PDF"
        onClick={() => setSearchExpanded((expanded) => !expanded)}
        className={`rounded p-1 ${searchExpanded ? 'bg-accent/10 text-accent' : 'text-text-secondary hover:bg-bg-hover'}`}
      >
        <Search className="w-3.5 h-3.5" />
      </button>
      {searchExpanded && (
        <form className="flex items-center gap-1" onSubmit={(event) => { event.preventDefault(); void searchPdf() }}>
          <label className="flex items-center gap-1">
            <span className="sr-only">Search this PDF</span>
            <input type="search" value={findText} onChange={(event) => setFindText(event.target.value)} onKeyDown={(event) => { if (event.key === 'Enter') { event.preventDefault(); void searchPdf() } }} placeholder="Search PDF" aria-label="Search PDF text" className="w-24 rounded border border-border bg-bg-input px-1.5 py-0.5 text-[10px] text-text-primary placeholder:text-text-muted" />
          </label>
          <span className="flex items-center gap-0.5 whitespace-nowrap text-[10px]" aria-live="polite">
            <button type="button" aria-label="Previous PDF search result" disabled={!findPages.length} onClick={() => moveFind(-1)} className="rounded p-0.5 hover:bg-bg-hover disabled:opacity-40 disabled:cursor-not-allowed"><ChevronLeft className="w-3 h-3" /></button>
            {findPages.length > 0 && <span>{findIndex + 1}/{findPages.length}</span>}
            <button type="button" aria-label="Next PDF search result" disabled={!findPages.length} onClick={() => moveFind(1)} className="rounded p-0.5 hover:bg-bg-hover disabled:opacity-40 disabled:cursor-not-allowed"><ChevronRight className="w-3 h-3" /></button>
          </span>
          {findStatus && <span className="whitespace-nowrap text-[10px] text-text-muted" aria-live="polite">{findStatus}</span>}
        </form>
      )}
    </div>
  )

  const links = (
    <div className="flex shrink-0 items-center gap-1">
      <a href={href} target="_blank" rel="noreferrer" className="flex items-center gap-1 rounded px-2 py-1 text-[10px] text-accent hover:bg-bg-hover hover:underline" title="Open in external tab">
        ext tab
      </a>
      <a href={href} download={filename || undefined} aria-label="Download PDF" title="Download PDF" className="rounded p-1 text-text-secondary hover:bg-bg-hover hover:text-text-primary">
        <Download className="w-3.5 h-3.5" />
      </a>
    </div>
  )

  return (
    <div className="h-full min-h-0 flex flex-col bg-bg-primary">
      <BreadcrumbsExtraBar name={filename || 'PDF'}>
        {zoomControls}
        {pageControls}
        {searchControl}
        {links}
      </BreadcrumbsExtraBar>
      <div ref={scrollRef} className="flex-1 min-h-0 overflow-auto bg-bg-tertiary p-3">
        {error ? (
          <div className="h-full flex flex-col items-center justify-center gap-2 p-6 text-center">
            <p className="text-[12px] text-red">{error}</p>
            <a href={href} target="_blank" rel="noreferrer" className="text-[12px] text-accent hover:underline">Open in external tab</a>
          </div>
        ) : (
          <>
            {loading && <div className="py-6 text-center text-[12px] text-text-muted">Loading PDF…</div>}
            {pdf && <PdfPages pdf={pdf} widthSource={scrollRef} zoomIndex={zoomIndex} />}
          </>
        )}
      </div>
    </div>
  )
}

function PdfPages({ pdf, widthSource, zoomIndex }: { pdf: PDFDocumentProxy; widthSource: RefObject<HTMLDivElement | null>; zoomIndex: number }) {
  const [available, setAvailable] = useState({ width: 0, height: 0 })

  useEffect(() => {
    const el = widthSource.current
    if (!el) return undefined
    const measure = () => setAvailable({ width: Math.max(0, el.clientWidth - 24), height: Math.max(0, el.clientHeight - 24) })
    measure()
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', measure)
      return () => window.removeEventListener('resize', measure)
    }
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [widthSource])

  return (
    <div className="flex w-max min-w-full flex-col items-center gap-3">
      {Array.from({ length: pdf.numPages }, (_, i) => (
        <PdfPage key={i + 1} pdf={pdf} pageNumber={i + 1} available={available} zoomIndex={zoomIndex} />
      ))}
    </div>
  )
}

function PdfPage({ pdf, pageNumber, available, zoomIndex }: { pdf: PDFDocumentProxy; pageNumber: number; available: { width: number; height: number }; zoomIndex: number }) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  const [size, setSize] = useState({ width: 0, height: 0 })

  useEffect(() => {
    if (!available.width || !available.height) return undefined
    let cancelled = false
    let task: RenderTask | null = null

    void (async () => {
      const page = await pdf.getPage(pageNumber)
      if (cancelled) return
      const base = page.getViewport({ scale: 1 })
      const scale = pdfPageScale(zoomIndex, base.width, base.height, available.width, available.height)
      const viewport = page.getViewport({ scale })
      const canvas = canvasRef.current
      const context = canvas?.getContext('2d')
      if (!canvas || !context) return

      const dpr = window.devicePixelRatio || 1
      const cssWidth = Math.floor(viewport.width)
      const cssHeight = Math.floor(viewport.height)
      canvas.width = Math.floor(cssWidth * dpr)
      canvas.height = Math.floor(cssHeight * dpr)
      canvas.style.width = `${cssWidth}px`
      canvas.style.height = `${cssHeight}px`
      setSize({ width: cssWidth, height: cssHeight })

      task = page.render({
        canvas,
        canvasContext: context,
        viewport,
        transform: dpr === 1 ? undefined : [dpr, 0, 0, dpr, 0, 0],
      })
      try {
        await task.promise
      } catch { /* cancelled while re-rendering */ }
    })()

    return () => {
      cancelled = true
      task?.cancel()
    }
  }, [pdf, pageNumber, available, zoomIndex])

  return (
    <div data-pdf-page={pageNumber} className="flex shrink-0 justify-center" style={{ width: Math.max(available.width, size.width) }}>
      <canvas
        ref={canvasRef}
        className="bg-white shadow-sm"
        style={{ width: size.width || undefined, height: size.height || undefined }}
        aria-label={`PDF page ${pageNumber}`}
      />
    </div>
  )
}
