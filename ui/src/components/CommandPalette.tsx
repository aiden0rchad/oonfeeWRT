import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { CSSProperties, KeyboardEvent as ReactKeyboardEvent } from 'react'
import { api } from '../lib/api'
import type { Client, Device } from '../lib/api'
import { clientEntries, deviceEntries, searchPalette } from '../lib/paletteSearch'
import type { PaletteEntry, PaletteGroupID, PaletteMatch, PaletteTarget } from '../lib/paletteSearch'
import { decimal } from '../lib/format'
import './CommandPalette.css'

const CLIENT_CACHE_MS = 30_000
// The server's page ceiling. Clients are searched in the browser, so one page
// is the whole searchable set; a larger inventory is reported, not hidden.
const CLIENT_LIMIT = 5000
const GROUP_LABELS: Record<PaletteGroupID, string> = { screens: 'Screens', settings: 'Settings', devices: 'Devices', clients: 'Clients' }
// Space between the search field and the palette opened under it.
const ANCHOR_GAP = 4

// The same rule ControllerUpdateNotice uses to decide a dialog owns the page.
const blockingModalSelector = [
  'dialog[open]',
  '[role="dialog"][aria-modal="true"]',
  '[role="alertdialog"][aria-modal="true"]',
].join(',')

function hasBlockingModal() {
  return Array.from(document.querySelectorAll<HTMLElement>(blockingModalSelector)).some((candidate) =>
    !candidate.classList.contains('command-palette') && !candidate.hidden && candidate.getAttribute('aria-hidden') !== 'true')
}

function applePlatform() {
  const nav = navigator as Navigator & { userAgentData?: { platform?: string } }
  return /mac|iphone|ipad|ipod/i.test(nav.userAgentData?.platform || nav.platform || '')
}

function isPaletteChord(event: KeyboardEvent) {
  if (event.key.toLowerCase() !== 'k' || event.altKey || event.shiftKey) return false
  return applePlatform() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey
}

/** '⌘K' on Apple platforms, 'Ctrl K' elsewhere. */
export function paletteShortcutLabel(): string {
  return applePlatform() ? '⌘K' : 'Ctrl K'
}

/**
 * Cmd+K (Apple) or Ctrl+K (elsewhere) toggles the palette from anywhere,
 * including a text field. While another modal owns the page the chord does not
 * open the palette, so it can never discard a half-filled editor by navigating
 * away. An open palette is the exception: the chord always closes it, because
 * the palette sits above whatever else is open and owns the keyboard.
 */
export function usePaletteShortcut(onToggle: () => void, enabled: boolean, paletteOpen: boolean): void {
  const toggle = useRef(onToggle)
  toggle.current = onToggle
  const isOpen = useRef(paletteOpen)
  isOpen.current = paletteOpen
  useEffect(() => {
    if (!enabled) return
    const onKey = (event: KeyboardEvent) => {
      if (event.repeat || event.isComposing || !isPaletteChord(event)) return
      if (!isOpen.current && hasBlockingModal()) return
      event.preventDefault()
      toggle.current()
    }
    // Capture phase: a screen handler that stops a key's propagation cannot
    // take the shortcut away.
    document.addEventListener('keydown', onKey, true)
    return () => document.removeEventListener('keydown', onKey, true)
  }, [enabled])
}

function SearchIcon() {
  return <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" aria-hidden="true">
    <circle cx="7" cy="7" r="4.5" /><path d="m10.5 10.5 3.5 3.5" />
  </svg>
}

/** The query inside `text`, marked, when `range` says where it is. */
function Marked({ text, range }: { text: string; range: [number, number] | null }) {
  if (!range) return <>{text}</>
  return <>{text.slice(0, range[0])}<mark>{text.slice(range[0], range[1])}</mark>{text.slice(range[1])}</>
}

/** Below 720 px the field is a 44 px icon button; the same query as CommandPalette.css and Shell.css. */
const NARROW_QUERY = '(max-width: 719.98px)'

/**
 * The top-bar search field, on every screen. Focusing it (Tab), clicking it or
 * pressing Enter or Space opens the palette. The palette hands focus back here
 * when it closes, and that return must not open it again: after a close the
 * field ignores focus until focus has left it once. Below 720 px it is an icon
 * button, which opens on activation only.
 */
export function PaletteTrigger({ open, onOpen }: { open: boolean; onOpen: () => void }) {
  const id = useId()
  const button = useRef<HTMLButtonElement>(null)
  // False from a close until focus leaves the field (or never came back to it).
  const armed = useRef(true)
  const wasOpen = useRef(open)
  // A layout effect: it runs before the dialog's own effect closes it and
  // returns focus, wherever the two sit in the tree.
  useLayoutEffect(() => {
    const closed = wasOpen.current && !open
    wasOpen.current = open
    if (!closed) return
    armed.current = false
    // The dialog restores focus while it closes, within the same task. If focus
    // did not come back here, there is nothing to ignore.
    const timer = window.setTimeout(() => {
      if (document.activeElement !== button.current) armed.current = true
    }, 0)
    return () => window.clearTimeout(timer)
  }, [open])
  return <button ref={button} className="app-palette-control" data-palette-anchor="" type="button"
    aria-label="Search devices, clients and screens"
    aria-describedby={`${id}-hint`}
    aria-haspopup="dialog"
    aria-keyshortcuts={applePlatform() ? 'Meta+K' : 'Control+K'}
    onFocus={() => {
      if (!armed.current || open) return
      if (typeof window.matchMedia === 'function' && window.matchMedia(NARROW_QUERY).matches) return
      onOpen()
    }}
    onBlur={() => { armed.current = true }}
    onClick={() => { if (!open) onOpen() }}>
    <SearchIcon />
    <span className="app-palette-control-text">Search devices, clients and screens</span>
    {/* The shortcut is drawn from data-keys by CSS, not as text: the visible text of the button must be the accessible name (WCAG 2.5.3). */}
    <kbd id={`${id}-hint`} className="app-palette-control-hint" data-keys={paletteShortcutLabel()} />
  </button>
}

interface ClientInventory {
  /** null until the first page has arrived. */
  rows: Client[] | null
  total: number
  loading: boolean
  error: string
}

/**
 * Jump to a screen, a device or a client by typing a few letters.
 *
 * A native modal dialog: the page behind is inert and the palette sits above
 * every other overlay. Screens and devices come from the caller and are
 * searchable at once; clients (seen in the last 24 hours) are fetched when the
 * palette opens, kept for 30 seconds, and matched in the browser.
 */
export function CommandPalette({ open, onClose, screens, devices, onSelect }: {
  open: boolean
  onClose: () => void
  screens: PaletteEntry[]
  devices: Device[]
  onSelect: (target: PaletteTarget) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const [inventory, setInventory] = useState<ClientInventory>({ rows: null, total: 0, loading: false, error: '' })
  const fetchedAt = useRef(0)
  const [anchor, setAnchor] = useState<{ top: number; right: number } | null>(null)
  const request = useRef(0)
  const isOpen = useRef(open)
  isOpen.current = open

  useEffect(() => {
    const element = dialog.current
    if (!element) return
    if (open && !element.open) {
      if (typeof element.showModal === 'function') element.showModal()
      else element.setAttribute('open', '')
    } else if (!open && element.open) {
      if (typeof element.close === 'function') element.close()
      else element.removeAttribute('open')
    }
  }, [open])

  useEffect(() => {
    if (!open) return
    if (fetchedAt.current !== 0 && Date.now() - fetchedAt.current < CLIENT_CACHE_MS) return
    // Only the newest request may answer, and none may after unmount.
    const current = ++request.current
    setInventory((state) => ({ ...state, loading: true }))
    api.clients({ limit: CLIENT_LIMIT }).then((page) => {
      if (current !== request.current) return
      fetchedAt.current = Date.now()
      setInventory({ rows: page.clients ?? [], total: page.total, loading: false, error: '' })
    }, (reason: unknown) => {
      if (current !== request.current) return
      // The last good list stays searchable under the error.
      setInventory((state) => ({ ...state, loading: false, error: reason instanceof Error ? reason.message : String(reason) }))
    })
  }, [open])
  useEffect(() => () => { request.current++ }, [])

  // Where the search field is, measured as the palette opens and whenever the
  // window changes size. The stylesheet uses it from 720 px up; with no field on
  // the page the palette keeps its own position.
  useLayoutEffect(() => {
    if (!open) return
    const measure = () => {
      const rect = document.querySelector('[data-palette-anchor]')?.getBoundingClientRect()
      if (!rect || (rect.width === 0 && rect.height === 0)) { setAnchor(null); return }
      const top = Math.round(rect.bottom + ANCHOR_GAP)
      const right = Math.max(0, Math.round(document.documentElement.clientWidth - rect.right))
      setAnchor((previous) => previous && previous.top === top && previous.right === right ? previous : { top, right })
    }
    measure()
    window.addEventListener('resize', measure)
    return () => window.removeEventListener('resize', measure)
  }, [open])

  // Closing here, before the caller navigates, matters twice over: the page is
  // no longer inert when the destination takes focus, and the dialog's own
  // focus restore has already run so it cannot take that focus back.
  const choose = (target: PaletteTarget) => {
    const element = dialog.current
    // The close event this raises must not report a second close.
    isOpen.current = false
    if (element?.open) {
      if (typeof element.close === 'function') element.close()
      else element.removeAttribute('open')
    }
    onClose()
    onSelect(target)
  }

  return <dialog
    ref={dialog}
    className="command-palette"
    aria-label="Search"
    data-anchored={anchor ? '' : undefined}
    style={anchor ? { '--palette-top': `${anchor.top}px`, '--palette-right': `${anchor.right}px` } as CSSProperties : undefined}
    onCancel={(event) => { event.preventDefault(); onClose() }}
    // The close event arrives a task after close(). By then the palette may
    // have been opened again, and that event must not close the new one.
    onClose={(event) => { if (isOpen.current && !event.currentTarget.open) onClose() }}
    onMouseDown={(event) => { if (event.target === event.currentTarget) onClose() }}
    onKeyDown={(event) => {
      // Reached only when focus sits on the dialog itself rather than inside
      // the panel, which handles its own keys and stops them there.
      if (isPaletteChord(event.nativeEvent)) return
      event.stopPropagation()
      if (event.key !== 'Escape') return
      event.preventDefault()
      onClose()
    }}
  >
    {open && <PaletteBody screens={screens} devices={devices} inventory={inventory} onClose={onClose} onChoose={choose} />}
  </dialog>
}

function PaletteBody({ screens, devices, inventory, onClose, onChoose }: {
  screens: PaletteEntry[]
  devices: Device[]
  inventory: ClientInventory
  onClose: () => void
  onChoose: (target: PaletteTarget) => void
}) {
  const id = useId()
  const input = useRef<HTMLInputElement>(null)
  const closeButton = useRef<HTMLButtonElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)

  const entries = useMemo(
    () => [...screens, ...deviceEntries(devices), ...clientEntries(inventory.rows ?? [])],
    [screens, devices, inventory.rows],
  )
  const groups = useMemo(() => searchPalette(entries, query), [entries, query])
  const flat = groups.flatMap((group) => group.matches)
  const highlighted = Math.min(active, Math.max(flat.length - 1, 0))
  const optionID = (index: number) => `${id}-option-${index}`
  const term = query.trim()

  useEffect(() => { input.current?.focus() }, [])
  useEffect(() => {
    const row = list.current?.querySelector<HTMLElement>('[aria-selected="true"]')
    if (typeof row?.scrollIntoView === 'function') row.scrollIntoView({ block: 'nearest' })
  }, [highlighted, query])

  const onKeyDown = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    // The chord carries on to the shortcut listener, which closes the palette.
    if (isPaletteChord(event.nativeEvent)) return
    // Nothing else typed here may reach the page's own window and document key
    // handlers: an open detail panel would close on this Escape as well.
    event.stopPropagation()
    // While an input method is composing, Enter, Escape and the arrows belong
    // to it: confirming a candidate must not open a result. keyCode 229 covers
    // browsers that do not set isComposing on that keydown.
    if (event.nativeEvent.isComposing || event.keyCode === 229) return
    if (event.key === 'Escape') {
      event.preventDefault()
      onClose()
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      if (flat.length === 0) return
      const step = event.key === 'ArrowDown' ? 1 : -1
      setActive((highlighted + step + flat.length) % flat.length)
    } else if (event.key === 'Enter') {
      if (event.target === closeButton.current) return
      event.preventDefault()
      const match = flat[highlighted]
      if (match) onChoose(match.entry.target)
    } else if (event.key === 'Tab') {
      // Two tab stops, and focus never leaves them.
      event.preventDefault()
      const next = document.activeElement === input.current ? closeButton.current : input.current
      next?.focus()
    }
  }

  const count = flat.length
  const announcement = count === 0
    ? (term ? `No matches for ${term}` : 'No results')
    : `${count} result${count === 1 ? '' : 's'}`
  const unsearched = inventory.rows !== null && inventory.total > inventory.rows.length

  let index = -1
  const option = (match: PaletteMatch) => {
    index++
    const at = index
    const { entry, range, detailRange } = match
    return <div key={entry.key} id={optionID(at)} role="option" aria-selected={at === highlighted}
      className="command-palette-option"
      onMouseMove={() => { if (at !== highlighted) setActive(at) }}
      onMouseDown={(event) => event.preventDefault()}
      onClick={() => onChoose(entry.target)}>
      <span className="command-palette-presence" data-online={entry.online === undefined ? undefined : String(entry.online)}
        data-paused={entry.paused ? 'true' : undefined} aria-hidden="true" />
      <span className="command-palette-option-copy">
        <span className="command-palette-option-label"><Marked text={entry.label} range={range} /></span>
        {entry.detail && <span className="command-palette-option-detail"><Marked text={entry.detail} range={detailRange} /></span>}
      </span>
    </div>
  }

  return <div className="command-palette-panel" onKeyDown={onKeyDown}>
    <div className="command-palette-field">
      <span className="command-palette-field-icon"><SearchIcon /></span>
      <input
        ref={input}
        type="search"
        role="combobox"
        className="command-palette-input"
        aria-label="Search screens, devices and clients"
        aria-expanded={count > 0}
        aria-controls={`${id}-list`}
        aria-activedescendant={count > 0 ? optionID(highlighted) : undefined}
        aria-autocomplete="list"
        placeholder="Search screens, devices and clients…"
        autoComplete="off"
        autoCorrect="off"
        autoCapitalize="off"
        spellCheck={false}
        enterKeyHint="go"
        value={query}
        onChange={(event) => { setQuery(event.target.value); setActive(0) }}
      />
      <button ref={closeButton} type="button" className="command-palette-close" aria-label="Close search" onClick={onClose}>×</button>
    </div>
    <div className="command-palette-results">
      <div ref={list} id={`${id}-list`} role="listbox" aria-label="Search results">
        {groups.map((group) => <div key={group.id} role="group" aria-labelledby={`${id}-${group.id}`} className="command-palette-group">
          <div id={`${id}-${group.id}`} className="command-palette-group-label" role="presentation">{GROUP_LABELS[group.id]}</div>
          {group.matches.map(option)}
          {group.total > group.matches.length && <div className="command-palette-more" role="presentation">
            {decimal(group.total - group.matches.length)} more — keep typing
          </div>}
        </div>)}
      </div>
      {count === 0 && term !== '' && <p className="command-palette-empty">No matches for “{term}”</p>}
      {inventory.rows === null && inventory.loading && <p className="command-palette-note" role="status">Loading clients…</p>}
      {inventory.error && <p className="command-palette-note" data-tone="critical" role="alert">Clients could not load: {inventory.error}</p>}
      {unsearched && <p className="command-palette-note">
        Only the first {decimal(inventory.rows!.length)} of {decimal(inventory.total)} clients are searchable here.
      </p>}
    </div>
    <div className="command-palette-hints" aria-hidden="true">
      <span><kbd>↑</kbd><kbd>↓</kbd> move</span><span><kbd>Enter</kbd> open</span><span><kbd>Esc</kbd> close</span>
    </div>
    <div className="command-palette-sr-only" aria-live="polite">{announcement}</div>
  </div>
}
