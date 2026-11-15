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

/** A device panel that is open, as the top bar's breadcrumb needs it. */
export interface OpenDevice {
  id: number
  /** Closes the panel; the breadcrumb's link back to the list does this. */
  close: () => void
}

/**
 * Where a device panel reports that it is open (and, with null, that it is gone),
 * so the top bar can say "Devices / <name>" whichever screen mounted the panel.
 */
export const OpenDeviceContext = createContext<(open: OpenDevice | null) => void>(() => {})
