import { useEffect } from 'react'

/**
 * Bind a keyboard shortcut.
 *
 * When focus is inside a text input / textarea / contenteditable, only
 * combos that carry a modifier (Cmd/Ctrl/Alt) still fire — those are
 * genuine shortcuts such as Cmd+Z undo. A bare key is treated as typing
 * and is never hijacked.
 */
export function useHotkey(
  combo: string,
  handler: (e: KeyboardEvent) => void,
  options: { preventDefault?: boolean; enabled?: boolean } = {},
) {
  const { preventDefault = true, enabled = true } = options

  useEffect(() => {
    if (!enabled) return
    const parts = combo.toLowerCase().split('+').map(s => s.trim())
    const key = parts[parts.length - 1]
    const needCtrl = parts.includes('ctrl') || parts.includes('cmd') || parts.includes('mod')
    const needShift = parts.includes('shift')
    const needAlt = parts.includes('alt') || parts.includes('option')

    function isEditable(el: EventTarget | null): boolean {
      if (!(el instanceof HTMLElement)) return false
      const tag = el.tagName
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
      if (el.isContentEditable) return true
      return false
    }

    function onKey(e: KeyboardEvent) {
      // In an editable element, only modifier combos count as shortcuts;
      // a bare key is ordinary typing and must not be hijacked.
      if (isEditable(e.target) && !needCtrl && !needAlt) return

      if (needCtrl && !(e.ctrlKey || e.metaKey)) return
      if (needShift && !e.shiftKey) return
      if (needAlt && !e.altKey) return
      if (!needCtrl && (e.ctrlKey || e.metaKey)) return

      if (e.key.toLowerCase() !== key) return
      if (preventDefault) e.preventDefault()
      handler(e)
    }

    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [combo, handler, preventDefault, enabled])
}