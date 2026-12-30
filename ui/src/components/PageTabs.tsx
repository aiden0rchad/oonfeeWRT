import { useEffect, useRef, type KeyboardEvent, type MouseEvent } from 'react'
import './PageTabs.css'

export interface PageTab { id: string; label: string; href: string }

/**
 * The 40 px row of tabs under the top bar. Each tab is a real link to its own
 * URL: a plain click selects it in place, a modified or middle click is left to
 * the browser (new tab, copy link). One tab stop; Left/Right (wrapping),
 * Home and End move between tabs.
 */
export function PageTabs({ label, tabs, current, onSelect, idPrefix }: {
  /** Accessible name of the tablist. */
  label: string
  tabs: PageTab[]
  /** Id of the selected tab. */
  current: string
  /** A plain click, or a key that moves to another tab. */
  onSelect: (id: string) => void
  /** Tab id `${idPrefix}-tab-${id}`; each tab controls `${idPrefix}-panel`. */
  idPrefix: string
}) {
  const tabID = (id: string) => `${idPrefix}-tab-${id}`
  const listRef = useRef<HTMLDivElement>(null)
  // A row wider than its space scrolls sideways: the selected tab is brought into it, so a tab opened from a link is
  // seen selected, and again when the row narrows while open (a window resized, or zoomed). Only the row scrolls,
  // never the page.
  useEffect(() => {
    const list = listRef.current
    if (!list) return
    const reveal = () => {
      const tab = list.querySelector<HTMLElement>(`[aria-selected="true"]`)
      if (!tab || list.scrollWidth <= list.clientWidth) return
      const left = tab.getBoundingClientRect().left - list.getBoundingClientRect().left + list.scrollLeft
      if (left < list.scrollLeft || left + tab.offsetWidth > list.scrollLeft + list.clientWidth) {
        list.scrollLeft = Math.max(0, left - (list.clientWidth - tab.offsetWidth) / 2)
      }
    }
    reveal()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(reveal)
    observer.observe(list)
    return () => observer.disconnect()
  }, [current])

  const onClick = (event: MouseEvent<HTMLAnchorElement>, id: string) => {
    if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    onSelect(id)
  }

  const onKeyDown = (event: KeyboardEvent<HTMLAnchorElement>, index: number) => {
    let next = index
    if (event.key === 'ArrowRight') next = (index + 1) % tabs.length
    else if (event.key === 'ArrowLeft') next = (index - 1 + tabs.length) % tabs.length
    else if (event.key === 'Home') next = 0
    else if (event.key === 'End') next = tabs.length - 1
    else return
    event.preventDefault()
    onSelect(tabs[next].id)
    requestAnimationFrame(() => document.getElementById(tabID(tabs[next].id))?.focus())
  }

  return <div className="page-tabs" role="tablist" aria-label={label} ref={listRef}>
    {tabs.map((tab, index) => <a
      key={tab.id}
      className="page-tab"
      role="tab"
      href={tab.href}
      id={tabID(tab.id)}
      aria-selected={tab.id === current}
      aria-controls={`${idPrefix}-panel`}
      tabIndex={tab.id === current ? 0 : -1}
      onClick={(event) => onClick(event, tab.id)}
      onKeyDown={(event) => onKeyDown(event, index)}
    >
      {tab.label}
    </a>)}
  </div>
}
