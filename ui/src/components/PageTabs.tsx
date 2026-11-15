import type { KeyboardEvent, MouseEvent } from 'react'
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

  return <div className="page-tabs" role="tablist" aria-label={label}>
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
