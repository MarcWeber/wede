import { ChevronDown, ChevronRight, ChevronUp } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'

export default function BreadcrumbsExtraBar({ path, name, children }: {
  path?: string | null
  name?: string
  children?: ReactNode
}) {
  const [expanded, setExpanded] = useState(false)
  const [hasOverflow, setHasOverflow] = useState(false)
  const contentRef = useRef<HTMLDivElement | null>(null)
  const barRef = useRef<HTMLDivElement | null>(null)
  const previousBarWidth = useRef<number | null>(null)
  const segments = path?.split('/').filter(Boolean) ?? []

  useEffect(() => {
    const content = contentRef.current
    const bar = barRef.current
    if (!content || !bar) return undefined

    const measure = () => {
      const barWidth = bar.clientWidth
      const widthChanged = previousBarWidth.current !== barWidth
      previousBarWidth.current = barWidth
      const previousFlexWrap = content.style.flexWrap
      content.style.flexWrap = 'nowrap'
      const overflowing = content.scrollWidth > content.clientWidth + 1
      content.style.flexWrap = previousFlexWrap

      if (expanded && !widthChanged) return
      setHasOverflow(overflowing)
      if (!overflowing) setExpanded(false)
    }

    measure()
    const resizeObserver = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(measure) : null
    resizeObserver?.observe(bar)
    resizeObserver?.observe(content)
    const mutationObserver = new MutationObserver(measure)
    mutationObserver.observe(content, { childList: true, subtree: true, characterData: true })
    window.addEventListener('resize', measure)
    return () => {
      resizeObserver?.disconnect()
      mutationObserver.disconnect()
      window.removeEventListener('resize', measure)
    }
  }, [expanded])

  return (
    <div ref={barRef} className="flex items-start gap-1 px-2 py-1 text-[11px] text-text-muted bg-bg-primary border-b border-border/50 shrink-0 select-none">
      <div
        ref={contentRef}
        className={`flex min-w-0 flex-1 items-center gap-2 ${expanded ? 'flex-wrap' : 'flex-nowrap overflow-x-auto whitespace-nowrap'}`}
        style={{ scrollbarWidth: 'none' }}
        title={path || name}
      >
        {segments.length > 0 ? (
          <div className={`flex items-center gap-0.5 ${expanded ? 'flex-wrap min-w-0' : 'shrink-0'}`}>
            {segments.map((segment, index) => (
              <span key={`${index}-${segment}`} className="flex items-center gap-0.5 shrink-0">
                {index > 0 && <ChevronRight className="w-3 h-3 opacity-40" />}
                <span className={`${index === segments.length - 1 ? 'text-text-secondary font-medium' : ''} ${expanded ? 'break-all whitespace-normal' : ''}`}>{segment}</span>
              </span>
            ))}
          </div>
        ) : name ? (
          <span className={`${expanded ? 'min-w-0 break-all whitespace-normal' : 'shrink-0'} text-text-secondary font-medium`}>{name}</span>
        ) : null}
        {children}
      </div>
      {(hasOverflow || expanded) && (
        <button
          type="button"
          aria-label={expanded ? 'Collapse toolbar to one line' : 'Expand toolbar to multiple lines'}
          aria-pressed={expanded}
          title={expanded ? 'Collapse toolbar to one line' : 'Expand toolbar to multiple lines'}
          onClick={() => setExpanded((value) => !value)}
          className={`flex h-5 w-5 shrink-0 items-center justify-center rounded ${expanded ? 'bg-accent/10 text-accent' : 'text-text-muted hover:bg-bg-hover hover:text-text-primary'}`}
        >
          {expanded ? <ChevronUp className="w-3 h-3" /> : <ChevronDown className="w-3 h-3" />}
        </button>
      )}
    </div>
  )
}
