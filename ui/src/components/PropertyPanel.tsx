import { createContext, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { DOCKED_QUERY, NARROW_QUERY, useMedia } from '../lib/media'
import { PageTabs } from './PageTabs'
import { copyText, DemoDialogNote } from './ui'
import { isDemo } from '../lib/mode'
import './PropertyPanel.css'

/**
 * Where the shell lets a property panel live (design direction 4.11: the docked
 * panel is placed by the shell, not as a fixed child of the content). `slot` is
 * the element beside the content; `setModal` makes the content inert while an
 * overlay or a sheet is open; `setHeld` keeps every route on the page while a
 * sheet's request is in flight. Without a host (a screen rendered on its own) the
 * panel renders in place.
 */
export interface PanelHost {
  slot: HTMLElement | null
  setModal: (modal: boolean) => void
  /** A sheet that cannot close (its request is in flight) reports true, and false when it can again or unmounts. */
  setHeld?: (held: boolean) => void
  /** True inside the shell: the panel waits for `slot` instead of rendering in place first. */
  hosted?: boolean
  /** True while any dialog is open; the apply bar, outside the inert content, goes inert with it. */
  modal?: boolean
}
export const PanelHostContext = createContext<PanelHost>({ slot: null, setModal: () => {} })

/**
 * Whether any dialog is open, for the shell to make the content inert. Each dialog reports that it opened (true) and
 * that it closed (false); the page is inert until every one that opened has closed, so one closing never frees the
 * page from another still open.
 */
export function useModalCounter(): [boolean, (modal: boolean) => void] {
  const open = useRef(0)
  const [modal, setModalState] = useState(false)
  const report = useCallback((next: boolean) => {
    open.current = Math.max(0, open.current + (next ? 1 : -1))
    setModalState(open.current > 0)
  }, [])
  return [modal, report]
}

/** Docked and non-modal at 1280 px and wider, a modal overlay from 720 px, a full-screen sheet below. */
export type PanelMode = 'docked' | 'overlay' | 'sheet'
export function usePanelMode(): PanelMode {
  const docked = useMedia(DOCKED_QUERY)
  const narrow = useMedia(NARROW_QUERY)
  return docked ? 'docked' : narrow ? 'sheet' : 'overlay'
}
/** The mode a panel shown full width takes: an overlay from 720 px (the sheet below is already full width). */
export function useWidePanelMode(wide: boolean): PanelMode {
  const mode = usePanelMode()
  return wide && mode !== 'sheet' ? 'overlay' : mode
}

export interface PanelTab {
  id: string
  label: string
  /** The panel's own URL with this tab, so a modified click opens it elsewhere. */
  href: string
}

// `:disabled` rather than `[disabled]`: a control switched off by a disabled fieldset (the demo's Manage tab) has no
// attribute of its own, and the browser skips it, so the trap must too.
const FOCUSABLE =
  'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), ' +
  'textarea:not(:disabled), [tabindex]:not([tabindex="-1"])'

/**
 * The property panel (design direction 4.3): a header with the subject's face,
 * previous and next, and close; the page tabs; a body that scrolls.
 *
 * Docked, it is `complementary`, the list beside it stays usable, Escape inside
 * it returns focus to the subject's row, and a polite live region names a new
 * subject. As an overlay or a sheet it is a modal dialog: the content behind is
 * inert, Tab is trapped (the logic `Sheet` uses), and Escape closes it.
 * Either way it opens with focus on its heading, and on closing focus goes to
 * the subject's row, else back where it was.
 */
type PanelProps = Parameters<typeof PanelBody>[0]

/**
 * Inside the shell the panel mounts only once the shell's slot exists, so its
 * focus effects run once against the DOM it keeps (a deep link on first load
 * renders before the slot is assigned). On its own, it renders in place.
 */
export function PropertyPanel(props: PanelProps) {
  const { slot, hosted } = useContext(PanelHostContext)
  if (hosted && !slot) return null
  return <PanelBody {...props} />
}

function PanelBody({
  name, glyph, meta, tabs, tab, onTab, tabsLabel = 'Sections', stepper, onClose, focusRow, focusRequest, wide = false, onWide, footer, children,
}: {
  /** The subject's name: the heading, and the panel's accessible name. */
  name: string
  /** 20 px glyph before the name. */
  glyph?: ReactNode
  /** The 12 px line under the name: state dot and word, role. */
  meta?: ReactNode
  tabs?: PanelTab[]
  tab?: string
  onTab?: (id: string) => void
  tabsLabel?: string
  /** Previous and next row. A missing handler is the end of the list in that direction. */
  stepper?: { noun: string; onPrevious?: () => void; onNext?: () => void }
  onClose: () => void
  /** Focuses the subject's row (or the table when that row has gone); false when there is none. */
  focusRow?: () => boolean
  /** A change moves focus to the heading: the subject was chosen with Enter or a click. */
  focusRequest?: number
  /**
   * Full width: the same panel over the whole content area, for a tab that does
   * not read well in 440 px. It is then modal at every width (an overlay); below
   * 720 px the sheet is already full width and the toggle is not offered.
   */
  wide?: boolean
  /** Offers the "Full width" toggle in the header. */
  onWide?: (wide: boolean) => void
  /** A row fixed below the body, outside its scroll: the actions of a form and their confirmations. */
  footer?: ReactNode
  children: ReactNode
}) {
  const mode = useWidePanelMode(wide)
  const modal = mode !== 'docked'
  const { slot, setModal } = useContext(PanelHostContext)
  const ref = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const body = useRef<HTMLDivElement>(null)
  const id = useId()
  const close = useRef(onClose)
  close.current = onClose
  const toRow = useRef(focusRow)
  toRow.current = focusRow
  // Where focus was when the panel opened, read while rendering, before any effect moves it.
  const [opener] = useState(() => {
    const candidate = typeof document === 'undefined' ? null : document.activeElement as HTMLElement | null
    return candidate && candidate !== document.body && typeof candidate.focus === 'function' ? candidate : null
  })

  // Declared before the focus effect on purpose: on closing, React runs the
  // cleanups in this order, so the content is no longer inert when focus goes
  // back into it.
  useEffect(() => {
    if (!modal) return
    const panel = ref.current
    setModal(true)
    const previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    const focusable = () => Array.from(panel?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [])
      // Inside a hidden tab body (Manage stays mounted) counts as hidden too, and a control a one-stop table has
      // taken out of the tab order (tabIndex -1, reached with arrow keys) is not a Tab stop the trap can wrap to.
      .filter((el) => !el.closest('[hidden]') && el.getAttribute('aria-hidden') !== 'true' && el.tabIndex >= 0)
    const onKey = (e: KeyboardEvent) => {
      // Escape closes the innermost open thing only. A disclosure opened over
      // the panel (the account menu, the navigation drawer) handles its key
      // first and calls preventDefault; the panel then leaves that key alone.
      // Likewise nothing is trapped while the panel's own page is inert.
      if (e.defaultPrevented || panel?.closest('[inert]')) return
      if (e.key === 'Escape') {
        e.preventDefault()
        close.current()
        return
      }
      if (e.key !== 'Tab') return
      const items = focusable()
      if (items.length === 0) {
        e.preventDefault()
        panel?.focus()
        return
      }
      const first = items[0]
      const last = items[items.length - 1]
      const active = document.activeElement
      if (e.shiftKey && (active === first || active === heading.current || !panel?.contains(active))) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && (active === last || !panel?.contains(active))) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', onKey)
    // Turning modal while open (a window made narrower): focus must not stay behind it.
    if (panel && !panel.contains(document.activeElement)) heading.current?.focus({ preventScroll: true })
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = previousOverflow
      setModal(false)
    }
  }, [modal, setModal])
  useEffect(() => {
    heading.current?.focus({ preventScroll: true })
    const panel = ref.current
    return () => {
      // The row of the subject shown last, which prev/next may have changed
      // since opening, else the opener. While the panel was modal the content
      // stays inert until the shell renders again, a frame or two later, and
      // nothing inert takes focus; so it is tried again each frame until it
      // lands. Focus that is already somewhere else, at the first try or a
      // later one, was put there by someone else (the reader tabbed on from a
      // docked panel, a note saying where the panel's subject went) and is
      // left alone. A panel still in the document did not close (StrictMode's
      // rehearsed unmount, a hot reload): the opener does not get focus, which
      // would fire its focus handlers while the panel opens.
      const landed = () => document.activeElement !== null && document.activeElement !== document.body &&
        !panel?.contains(document.activeElement)
      const back = (frames: number) => {
        if (panel?.isConnected || landed()) return
        if (!(toRow.current?.() && landed()) && opener?.isConnected) opener.focus({ preventScroll: true })
        if (!landed() && frames > 0) requestAnimationFrame(() => back(frames - 1))
      }
      back(10)
    }
  }, [opener])

  const requested = useRef(focusRequest)
  useEffect(() => {
    if (requested.current === focusRequest) return
    requested.current = focusRequest
    heading.current?.focus({ preventScroll: true })
  }, [focusRequest])

  const onDockedKey = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    if (modal || event.key !== 'Escape' || event.defaultPrevented) return
    event.preventDefault()
    if (!toRow.current?.()) close.current()
  }

  // Docked, a new subject is said politely; focus stays where the reader is.
  const [announcement, setAnnouncement] = useState('')
  const announced = useRef(name)
  useEffect(() => {
    if (announced.current === name) return
    announced.current = name
    if (!modal) setAnnouncement(`Showing ${name}`)
  }, [name, modal])

  // A body with nothing focusable in it, tabbed or not, is a tab stop itself (4.3), so its text can be reached and
  // scrolled from the keyboard; a read-only panel (Roaming status) has no control to scroll it into view.
  const [bodyFocusable, setBodyFocusable] = useState(true)
  useLayoutEffect(() => {
    const has = Array.from(body.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? []).some((el) => !el.closest('[hidden]'))
    if (has !== bodyFocusable) setBodyFocusable(has)
  })

  const tabsID = `${id}tabs`
  const panel = (
    <>
      {mode === 'overlay' && <div className="property-panel-scrim" aria-hidden="true" data-panel-scrim onMouseDown={() => close.current()} />}
      <div
        ref={ref}
        className="property-panel"
        data-mode={mode}
        data-wide={wide && mode === 'overlay' ? 'true' : undefined}
        tabIndex={-1}
        role={modal ? 'dialog' : 'complementary'}
        aria-modal={modal || undefined}
        aria-labelledby={modal ? `${id}heading` : undefined}
        aria-describedby={modal && isDemo ? `${id}demo` : undefined}
        aria-label={modal ? undefined : `Details: ${name}`}
        onKeyDown={onDockedKey}
      >
        {modal && isDemo && <DemoDialogNote id={`${id}demo`} />}
        <div className="property-panel-header">
          {glyph && <span className="property-panel-glyph" aria-hidden="true">{glyph}</span>}
          <div className="property-panel-face">
            <h2 ref={heading} id={`${id}heading`} className="property-panel-name" tabIndex={-1}>{name}</h2>
            {meta && <div className="property-panel-meta">{meta}</div>}
          </div>
          <div className="property-panel-actions">
            {onWide && mode !== 'sheet' && (
              <PanelButton label="Full width" pressed={wide} onClick={() => onWide(!wide)}>
                {wide ? <path d="M2.5 8h4m0 0-2-2m2 2-2 2M13.5 8h-4m0 0 2-2m-2 2 2 2" /> : <path d="M6.5 8h-4m0 0 2-2m-2 2 2 2M9.5 8h4m0 0-2-2m2 2-2 2" />}
              </PanelButton>
            )}
            {stepper && <>
              <PanelButton label={`Previous ${stepper.noun}`} onClick={stepper.onPrevious}>
                <path d="m4 10 4-4 4 4" />
              </PanelButton>
              <PanelButton label={`Next ${stepper.noun}`} onClick={stepper.onNext}>
                <path d="m4 6 4 4 4-4" />
              </PanelButton>
            </>}
            <PanelButton label="Close" onClick={() => close.current()}>
              <path d="m4 4 8 8m0-8-8 8" />
            </PanelButton>
          </div>
        </div>
        {tabs && tab && onTab && (
          <PageTabs label={tabsLabel} tabs={tabs} current={tab} onSelect={onTab} idPrefix={tabsID} />
        )}
        <div className="property-panel-body">
          <div
            ref={body}
            className="property-panel-content"
            id={tabs ? `${tabsID}-panel` : undefined}
            role={tabs ? 'tabpanel' : !bodyFocusable ? 'region' : undefined}
            aria-labelledby={tabs && tab ? `${tabsID}-tab-${tab}` : !bodyFocusable ? `${id}heading` : undefined}
            tabIndex={!bodyFocusable ? 0 : undefined}
          >
            {children}
          </div>
        </div>
        {footer != null && <div className="property-panel-footer">{footer}</div>}
        {!modal && <div className="property-panel-sr" aria-live="polite">{announcement}</div>}
      </div>
    </>
  )
  return slot ? createPortal(panel, slot) : panel
}

/**
 * A 32 px icon button in the panel header (44 px under a coarse pointer). With
 * no handler it is at the end of the list: announced as unavailable but kept
 * focusable, so focus is not lost when the last row is reached. `pressed` makes it a toggle.
 */
function PanelButton({ label, onClick, pressed, children }: { label: string; onClick?: () => void; pressed?: boolean; children: ReactNode }) {
  return (
    <button type="button" className="property-panel-button" aria-label={label} aria-disabled={onClick ? undefined : true}
      aria-pressed={pressed} onClick={onClick}>
      <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5"
        strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">{children}</svg>
    </button>
  )
}

/** A section of a panel tab: a 15 px heading, hairline-separated from the one before, never boxed. */
export function PanelSection({ title, className, children }: { title?: ReactNode; className?: string; children: ReactNode }) {
  return (
    <section className={className ? `panel-section ${className}` : 'panel-section'}>
      {title && <h3 className="panel-section-title">{title}</h3>}
      {children}
    </section>
  )
}

/** The property list: label column of 128 px, values that wrap rather than truncate. */
export function PropList({ children }: { children: ReactNode }) {
  return <dl className="prop-list">{children}</dl>
}

/** One row of a property list. `copy` draws the value in monospace with a copy button (MAC, IP). */
export function PropRow({ label, copy, children }: { label: string; copy?: boolean; children: ReactNode }) {
  return (
    <div className="prop-row">
      <dt>{label}</dt>
      <dd>{copy ? <CopyValue label={label}>{children}</CopyValue> : children}</dd>
    </div>
  )
}

function CopyValue({ label, children }: { label: string; children: ReactNode }) {
  const value = useRef<HTMLSpanElement>(null)
  const [message, setMessage] = useState('')
  useEffect(() => {
    if (!message) return
    const timer = window.setTimeout(() => setMessage(''), 2000)
    return () => window.clearTimeout(timer)
  }, [message])
  return (
    <span className="prop-copy">
      <span ref={value} className="prop-mono">{children}</span>
      <button type="button" className="prop-copy-button" aria-label={`Copy ${label}`}
        onClick={async () => { if (value.current) setMessage(await copyText(value.current)) }}>
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5"
          strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
          <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" /><path d="M10.5 3.5v-.5A1.5 1.5 0 0 0 9 1.5H4A1.5 1.5 0 0 0 2.5 3v5A1.5 1.5 0 0 0 4 9.5h.5" />
        </svg>
      </button>
      <span className="prop-copy-message" aria-live="polite">{message}</span>
    </span>
  )
}
