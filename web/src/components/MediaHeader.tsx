import { ExternalLink, type LucideIcon } from 'lucide-react'

function formatBytes(bytes: number): string {
  if (bytes < 1024) return bytes + ' B'
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + ' KB'
  return (bytes / (1024 * 1024)).toFixed(1) + ' MB'
}

export default function MediaHeader({ icon: Icon, filename, size, href, nameLink = false }: {
  icon: LucideIcon
  filename?: string
  size?: number
  href?: string
  nameLink?: boolean
}) {
  const label = (
    <>
      <Icon className="w-3.5 h-3.5 text-text-muted shrink-0" />
      <span className="font-medium text-text-secondary truncate">{filename}</span>
      {size != null && <span className="text-text-muted opacity-60 shrink-0">{formatBytes(size)}</span>}
    </>
  )
  return (
    <div className="flex items-center gap-2 px-3 py-1.5 border-b border-border bg-bg-secondary text-[11px] shrink-0">
      {nameLink && href ? (
        <a
          href={href}
          target="_blank"
          rel="noreferrer"
          className="flex items-center gap-2 min-w-0 flex-1 hover:underline"
          title="Open in external tab"
        >
          {label}
        </a>
      ) : (
        <div className="flex items-center gap-2 min-w-0 flex-1">{label}</div>
      )}
      {href && (
        <a
          href={href}
          target="_blank"
          rel="noreferrer"
          className="ml-auto flex items-center gap-1 text-accent hover:underline shrink-0"
          title="Open in external tab"
        >
          ext tab <ExternalLink className="w-3 h-3" />
        </a>
      )}
    </div>
  )
}