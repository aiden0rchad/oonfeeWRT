import { useSyncExternalStore } from 'react'

/**
 * Row density (design direction 5.1). Two values that change four tokens in
 * tokens.css (row height, cell padding, property-row minimum, section gap) and
 * nothing else: no screen, component or test forks on it. Stored per browser
 * and applied as `data-density` on the root element.
 */
export type Density = 'comfortable' | 'compact'

export const DENSITY_KEY = 'oonfeewrt:density'

export const densityChoices: { id: Density; label: string }[] = [
  { id: 'comfortable', label: 'Comfortable' },
  { id: 'compact', label: 'Compact' },
]

/** The stored choice; anything else (nothing stored, blocked storage) is the default. */
export function readDensity(): Density {
  try {
    return window.localStorage.getItem(DENSITY_KEY) === 'compact' ? 'compact' : 'comfortable'
  } catch {
    return 'comfortable'
  }
}

/** Puts a density on the root element and stores it. */
export function applyDensity(density: Density) {
  document.documentElement.dataset.density = density
  try {
    window.localStorage.setItem(DENSITY_KEY, density)
  } catch {
    // The setting still applies for this session when storage is blocked.
  }
}

function subscribe(onChange: () => void) {
  if (typeof MutationObserver === 'undefined') return () => {}
  const observer = new MutationObserver(onChange)
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['data-density'] })
  return () => observer.disconnect()
}

function current(): Density {
  return document.documentElement.dataset.density === 'compact' ? 'compact' : 'comfortable'
}

/** The density on the root now, for code that measures what the tokens draw (the table's windowing). */
export function useDensity(): Density {
  return useSyncExternalStore(subscribe, current, () => 'comfortable')
}
