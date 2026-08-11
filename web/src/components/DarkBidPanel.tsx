import { useMemo } from 'react'
import { splitByDarkBid, scanDarkBid } from '../lib/darkBid'

interface DarkBidPanelProps {
  /** The text to scan + display with highlights. */
  text: string
  /**
   * Optional pre-computed warnings (e.g. from the backend's parser).
   * If absent, the panel computes its own scan client-side so the
   * affordance still works for users that haven't re-parsed yet.
   */
  warnings?: Array<{ phrase: string; count: number }>
  /** Optional title override. */
  title?: string
  /** Optional className for the wrapper. */
  className?: string
}

/**
 * Renders a body of text with red-flag phrases wrapped in a `<mark>`
 * with a danger-style background, plus a summary chip of how many
 * distinct phrases were flagged. The component is intentionally
 * framework-light: no router state, no queries — it can be embedded
 * anywhere a plain text preview is shown (MaterialPanel, chapter
 * editor preview, audit-issue callout, etc.).
 */
export function DarkBidPanel({ text, warnings, title = '暗标风险扫描', className }: DarkBidPanelProps) {
  const clientWarnings = useMemo(() => scanDarkBid(text), [text])
  const effective = warnings && warnings.length > 0 ? warnings : clientWarnings
  const segments = useMemo(() => splitByDarkBid(text), [text])
  const totalHits = effective.reduce((sum, w) => sum + w.count, 0)

  if (totalHits === 0) {
    return (
      <div className={className}>
        <div className="flex items-center gap-2 text-xs text-ink-500 dark:text-ink-400">
          <ShieldOkIcon />
          <span>未检测到暗标风险短语。</span>
        </div>
      </div>
    )
  }

  return (
    <div className={className}>
      <div className="flex items-center gap-2 mb-1.5 text-xs font-medium">
        <ShieldWarnIcon />
        <span className="text-rose-700 dark:text-rose-300">{title}</span>
        <span className="px-1.5 py-0.5 rounded-full bg-rose-50 dark:bg-rose-900/30 text-rose-700 dark:text-rose-300 tabular-nums">
          {effective.length} 个短语 / {totalHits} 次
        </span>
      </div>
      <div className="text-xs leading-relaxed text-ink-700 dark:text-ink-200 whitespace-pre-wrap break-words max-h-48 overflow-y-auto scrollbar-thin border border-rose-200/60 dark:border-rose-800/50 rounded-md p-2 bg-rose-50/30 dark:bg-rose-900/10">
        {segments.map((seg, i) =>
          seg.flagged ? (
            <mark
              key={i}
              data-testid="dark-bid-mark"
              className="bg-rose-200/80 dark:bg-rose-700/40 text-rose-900 dark:text-rose-100 rounded px-0.5"
              title="暗标风险短语：标书中不应出现此类表达"
            >
              {seg.text}
            </mark>
          ) : (
            <span key={i}>{seg.text}</span>
          )
        )}
      </div>
      <ul className="mt-1.5 text-[11px] text-ink-500 dark:text-ink-400 space-y-0.5">
        {effective.map((w) => (
          <li key={w.phrase} className="flex items-center gap-1.5">
            <span className="font-mono text-rose-700 dark:text-rose-300">{w.phrase}</span>
            <span>× {w.count}</span>
          </li>
        ))}
      </ul>
    </div>
  )
}

function ShieldOkIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
      <polyline points="9 12 11 14 15 10" />
    </svg>
  )
}

function ShieldWarnIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
      <line x1="12" y1="8" x2="12" y2="13" />
      <line x1="12" y1="17" x2="12.01" y2="17" />
    </svg>
  )
}
