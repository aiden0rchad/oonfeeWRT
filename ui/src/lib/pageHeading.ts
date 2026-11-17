import { createContext } from 'react'

/** Moves focus to the page's one <h1> (the top-bar title). Focus from script draws no
 *  ring (design direction 4.12). Returns false when the page has no <h1>. */
export function focusPageHeading(): boolean {
  const heading = document.querySelector<HTMLElement>('h1')
  if (!heading) return false
  heading.tabIndex = -1
  heading.focus()
  return true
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
