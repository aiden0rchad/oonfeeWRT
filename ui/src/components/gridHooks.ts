import { useCallback, useEffect, useRef, useState } from 'react'
import { parsePrefs } from '../lib/columns'
import type { ColumnPrefs } from '../lib/columns'

/**
 * Column visibility, order and widths that survive a reload.
 *
 * localStorage, keyed by grid (`oonfee.columns.<grid>`). The choices are per
 * browser: they do not follow an operator to another machine.
 */
export function useColumnPrefs(
  gridKey: string,
): [ColumnPrefs, (v: ColumnPrefs) => void] {
  const storageKey = `oonfee.columns.${gridKey}`
  const [prefs, setPrefs] = useState<ColumnPrefs>(() => parsePrefs(read(storageKey)))
  const set = (v: ColumnPrefs) => {
    setPrefs(v)
    try {
      localStorage.setItem(storageKey, JSON.stringify(v))
    } catch {
      /* private mode, or a full quota: the grid still works for this session */
    }
  }
  return [prefs, set]
}

/**
 * Read one key, tolerating a localStorage that is not there.
 *
 * The guard is around the ACCESS, not just the parse. Reaching for
 * localStorage throws outright in some browsers (Safari's private mode
 * historically, and any profile with site data blocked) and this runs inside a
 * useState initialiser, so an exception does not degrade a preference: it
 * unmounts the screen.
 */
function read(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

function readQuery<K extends string>(defaults: Record<K, string>): Record<K, string> {
  const params = new URLSearchParams(window.location.search)
  const out = { ...defaults }
  for (const key of Object.keys(defaults) as K[]) {
    const stored = params.get(key)
    if (stored !== null) out[key] = stored
  }
  return out
}

/**
 * A list's applied filters, kept in the query string of the current URL.
 *
 * `defaults` names every key and the value it has on a bare URL. A key is
 * written only while it differs from its default, and a default that the
 * operator cleared is written as `key=` so the cleared state also survives a
 * reload and a shared link. Other parameters in the URL are left alone.
 *
 * A change replaces the current history entry: Back leaves the list rather
 * than undoing one filter at a time, and returning to the list through history
 * restores the filters of that entry.
 */
export function useUrlFilters<K extends string>(
  defaults: Record<K, string>,
): [Record<K, string>, (patch: Partial<Record<K, string>>) => void] {
  const initial = useRef(defaults)
  const [values, setValues] = useState(() => readQuery(initial.current))
  const current = useRef(values)
  current.current = values

  useEffect(() => {
    const follow = () => setValues(readQuery(initial.current))
    window.addEventListener('popstate', follow)
    return () => window.removeEventListener('popstate', follow)
  }, [])

  const set = useCallback((patch: Partial<Record<K, string>>) => {
    const next = { ...current.current, ...patch }
    current.current = next
    setValues(next)
    const params = new URLSearchParams(window.location.search)
    for (const key of Object.keys(initial.current) as K[]) {
      if (next[key] === initial.current[key]) params.delete(key)
      else params.set(key, next[key])
    }
    const query = params.toString()
    const url = window.location.pathname + (query ? `?${query}` : '') + window.location.hash
    if (url !== window.location.pathname + window.location.search + window.location.hash) {
      window.history.replaceState(window.history.state, '', url)
    }
  }, [])

  return [values, set]
}
