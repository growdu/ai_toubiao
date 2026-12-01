import { describe, it, expect } from 'vitest'
import { scanDarkBid, splitByDarkBid, DARK_BID_PHRASES } from './darkBid'

describe('scanDarkBid', () => {
  it('returns empty for empty input', () => {
    expect(scanDarkBid('')).toEqual([])
  })

  it('counts every phrase occurrence', () => {
    const text = '我们 志在必得；同时关系到位；再次志在必得。'
    const result = scanDarkBid(text)
    const map = Object.fromEntries(result.map(w => [w.phrase, w.count]))
    expect(map['志在必得']).toBe(2)
    expect(map['关系到位']).toBe(1)
  })

  it('returns nothing for clean text', () => {
    expect(scanDarkBid('公开招标 综合评分 客观中立')).toEqual([])
  })

  it('keeps the backend phrase list in sync', () => {
    // The list MUST match the Go side. If a phrase gets added in
    // `darkbid/darkbid.go` and the lint script catches it, this
    // assertion should be updated together.
    expect(new Set(DARK_BID_PHRASES)).toEqual(new Set([
      '期望中标', '志在必得', '关系到位', '内部消息', '有内部关系',
      '老板已经打过招呼', '和 XX 关系铁', '已经内定', '我们有人',
      '找对人', '打包票', '保过',
    ]))
  })
})

describe('splitByDarkBid', () => {
  it('returns a single unflagged segment when no phrase is present', () => {
    const segs = splitByDarkBid('hello world')
    expect(segs).toEqual([{ text: 'hello world', flagged: false }])
  })

  it('flags only the matched substrings', () => {
    const segs = splitByDarkBid('我们志在必得拿下这个项目')
    const flagged = segs.filter(s => s.flagged).map(s => s.text)
    expect(flagged).toEqual(['志在必得'])
  })

  it('handles adjacent matches without losing boundary characters', () => {
    const segs = splitByDarkBid('保过打包票')
    const flagged = segs.filter(s => s.flagged).map(s => s.text)
    // '保过' [0,2) and '打包票' [2,5) touch, so the scanner merges them into
    // a single highlight run — no character is lost, and the rendered
    // result is identical to two adjacent <mark> elements.
    expect(flagged).toEqual(['保过打包票'])
    // Reassemble == original
    expect(segs.map(s => s.text).join('')).toBe('保过打包票')
  })
})
