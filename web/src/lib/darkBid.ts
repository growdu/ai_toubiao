// Lightweight dark-bid highlighter for the frontend.
//
// Mirrors `backend/services/document-svc/internal/darkbid` so the
// pre-audit warnings that the parser surfaces can be highlighted in
// chapter content / material views without waiting for the audit
// stage. The phrase list MUST stay in sync with the backend — the
// `tools/lint-dark-bid-vocab.sh` script in the repo root enforces that
// by diffing both copies.

export const DARK_BID_PHRASES: readonly string[] = [
  '期望中标',
  '志在必得',
  '关系到位',
  '内部消息',
  '有内部关系',
  '老板已经打过招呼',
  '和 XX 关系铁',
  '已经内定',
  '我们有人',
  '找对人',
  '打包票',
  '保过',
] as const

export interface DarkBidWarning {
  phrase: string
  count: number
}

/** Count occurrences of every DARK_BID_PHRASE in `text`. */
export function scanDarkBid(text: string): DarkBidWarning[] {
  if (!text) return []
  const out: DarkBidWarning[] = []
  for (const phrase of DARK_BID_PHRASES) {
    const count = countOccurrences(text, phrase)
    if (count > 0) out.push({ phrase, count })
  }
  return out
}

function countOccurrences(haystack: string, needle: string): number {
  if (!needle) return 0
  let count = 0
  let from = 0
  while (true) {
    const idx = haystack.indexOf(needle, from)
    if (idx === -1) return count
    count++
    from = idx + needle.length
  }
}

export interface HighlightSegment {
  text: string
  flagged: boolean
}

/** Split `text` into alternating flagged / non-flagged segments. */
export function splitByDarkBid(text: string): HighlightSegment[] {
  if (!text) return []
  // Build a sorted list of match ranges, then merge overlapping ones.
  const ranges: Array<[number, number]> = []
  for (const phrase of DARK_BID_PHRASES) {
    if (!phrase) continue
    let from = 0
    while (true) {
      const idx = text.indexOf(phrase, from)
      if (idx === -1) break
      ranges.push([idx, idx + phrase.length])
      from = idx + phrase.length
    }
  }
  if (ranges.length === 0) return [{ text, flagged: false }]
  ranges.sort((a, b) => a[0] - b[0])
  const merged: Array<[number, number]> = []
  for (const [s, e] of ranges) {
    const last = merged[merged.length - 1]
    if (last && s <= last[1]) last[1] = Math.max(last[1], e)
    else merged.push([s, e])
  }
  const out: HighlightSegment[] = []
  let cursor = 0
  for (const [s, e] of merged) {
    if (s > cursor) out.push({ text: text.slice(cursor, s), flagged: false })
    out.push({ text: text.slice(s, e), flagged: true })
    cursor = e
  }
  if (cursor < text.length) out.push({ text: text.slice(cursor), flagged: false })
  return out
}
