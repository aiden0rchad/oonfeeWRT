import type { ClientKind } from '../lib/api'

/**
 * Functional illustrations, never manufacturer identities. The client kinds
 * (phone … smart_home) draw the controller's inferred type, which is a guess:
 * they are only drawn beside the words that say so ("Likely phone, by name").
 */
export function DeviceGlyph({
  kind,
  size = 32,
  strokeWidth = 2,
}: {
  kind: 'gateway' | 'ap' | 'switch' | 'client' | 'wireless' | 'unknown' | ClientKind
  size?: number
  /** In the 64-unit grid; the inferred type draws at 16 px with 6, a 1.5 px line. */
  strokeWidth?: number
}) {
  return (
    <svg width={size} height={size} viewBox="0 0 64 64" fill="none" stroke="currentColor" strokeWidth={strokeWidth}
      strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
      {kind === 'gateway' ? <>
        <path d="M12 38V16m40 22V16M9 38h46v14H9zM17 45h1m7 0h1m7 0h1M43 44h6" />
        <path d="M23 23a14 14 0 0 1 18 0m-13 6a6 6 0 0 1 8 0" opacity=".65" />
      </> : kind === 'ap' ? <>
        <rect x="16" y="10" width="32" height="44" rx="12" />
        <path d="M22 25a15 15 0 0 1 20 0m-16 6a9 9 0 0 1 12 0M30 37a3 3 0 0 1 4 0M29 47h6" />
      </> : kind === 'switch' ? <>
        <rect x="7" y="21" width="50" height="23" rx="5" />
        <path d="M14 29h6v7h-6zm12 0h6v7h-6zm12 0h6v7h-6zM50 29v7M16 44v5m32-5v5" />
      </> : kind === 'wireless' ? <>
        <circle cx="32" cy="45" r="3" />
        <path d="M24 36a12 12 0 0 1 16 0M16 27a24 24 0 0 1 32 0M8 18a36 36 0 0 1 48 0" />
      </> : kind === 'phone' ? <>
        <rect x="20" y="7" width="24" height="50" rx="6" />
        <path d="M29 50h6" />
      </> : kind === 'tablet' ? <>
        <rect x="11" y="9" width="42" height="46" rx="6" />
        <path d="M29 48h6" />
      </> : kind === 'computer' ? <>
        <rect x="13" y="14" width="38" height="27" rx="3" />
        <path d="M7 48h50l-6-7H13z" />
      </> : kind === 'tv' ? <>
        <rect x="7" y="12" width="50" height="32" rx="4" />
        <path d="M32 44v8m-11 3h22" />
      </> : kind === 'speaker' ? <>
        <rect x="17" y="7" width="30" height="50" rx="8" />
        <circle cx="32" cy="37" r="9" />
        <circle cx="32" cy="18" r="3" />
      </> : kind === 'printer' ? <>
        <path d="M19 24V10h26v14" />
        <rect x="8" y="24" width="48" height="20" rx="4" />
        <path d="M19 37h26v17H19zM46 31h2" />
      </> : kind === 'camera' ? <>
        <path d="M22 18l4-7h12l4 7" />
        <rect x="8" y="18" width="48" height="34" rx="6" />
        <circle cx="32" cy="35" r="10" />
      </> : kind === 'console' ? <>
        <path d="M21 21h22a13 13 0 0 1 13 13v5a8 8 0 0 1-14 5l-4-4H26l-4 4a8 8 0 0 1-14-5v-5a13 13 0 0 1 13-13z" />
        <path d="M20 28v10m-5-5h10M42 30h.01M47 35h.01" />
      </> : kind === 'smart_home' ? <>
        <path d="M9 30L32 11l23 19M15 25v28h34V25" />
        <path d="M26 41a8 8 0 0 1 12 0M32 47h.01" />
      </> : <>
        <rect x="17" y="17" width="30" height="30" rx="10" />
        <path d="M25 10v7m14-7v7M25 47v7m14-7v7M10 25h7m-7 14h7m30-14h7m-7 14h7" />
        {kind === 'unknown' ? <path d="M28 27a4 4 0 1 1 6 4c-2 1-2 2-2 3M32 38h.01" /> : <circle cx="32" cy="32" r="5" />}
      </>}
    </svg>
  )
}
