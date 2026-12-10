import { useEffect, useState } from 'react'

/** Whether a media query matches now, following later changes. False where matchMedia is missing. */
export function useMedia(query: string): boolean {
  const [matches, setMatches] = useState(() => typeof window.matchMedia === 'function' && window.matchMedia(query).matches)
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const media = window.matchMedia(query)
    const follow = () => setMatches(media.matches)
    follow()
    media.addEventListener('change', follow)
    return () => media.removeEventListener('change', follow)
  }, [query])
  return matches
}

/** Below 720 px: list rows, full-screen sheets (design direction 4.11). */
export const NARROW_QUERY = '(max-width: 719.98px)'
/** 1280 px and wider: the property panel docks beside the content. */
export const DOCKED_QUERY = '(min-width: 1280px)'
