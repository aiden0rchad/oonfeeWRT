import { createContext } from 'react'

/** Moves focus to the page's one <h1> (the top-bar title). Focus from script draws no
 *  ring (design direction 4.12). Returns false when the page has no <h1>.
 *  A closing panel turns the top bar's breadcrumb back into the plain title, a new <h1>
 *  drawn a moment later; focus follows it instead of falling to <body>. */
export function focusPageHeading(): boolean {
  const heading = document.querySelector<HTMLElement>('h1')
  if (!heading) return false
  const focus = (target: HTMLElement) => { target.tabIndex = -1; target.focus() }
  focus(heading)
  // Watched for a few frames: while it keeps focus, nothing to do; if it is replaced, focus has fallen to <body>.
  const follow = (frames: number) => requestAnimationFrame(() => {
    const active = document.activeElement
    if (active === heading) { if (frames > 0) follow(frames - 1); return }
    if (active !== null && active !== document.body) return
    const next = document.querySelector<HTMLElement>('h1')
    if (next) focus(next)
  })
  follow(5)
  return true
}

/**
 * A panel's `focusRow` for a table page: the subject's own row when it is listed. A subject
 * with no row (an id the list no longer holds) answers false while its panel is open, so a
 * docked panel's Escape closes it instead of moving focus to some other row and staying open.
 * Once the panel has closed, the table's tab stop takes focus, else the page heading.
 */
export function focusSubjectRow(page: HTMLElement, own: HTMLElement | null, panelOpen: boolean): boolean {
  if (own) { own.focus({ preventScroll: true }); return true }
  if (panelOpen) return false
  const stop = page.querySelector<HTMLElement>('tr[data-row][tabindex="0"]')
  if (stop) { stop.focus({ preventScroll: true }); return true }
  return focusPageHeading()
}

/** A property panel that is open, as the top bar's breadcrumb needs it. */
export type OpenPanel =
  /** A device: the bar names it from the shell's own device list, which stays current. */
  | { device: number; close: () => void }
  /** Any other subject (a client) names itself. */
  | { name: string; close: () => void }

/**
 * Where a panel reports that it is open (and, with null, that it is gone), so
 * the top bar can say "Devices / <name>" or "Clients / <name>" whichever screen
 * mounted the panel. `close` is what the breadcrumb's link back to the list does.
 */
export const OpenPanelContext = createContext<(open: OpenPanel | null) => void>(() => {})
