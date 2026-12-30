import { useContext, useEffect, useId, useRef } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { PanelHostContext } from './PropertyPanel'
import { DemoDialogNote } from './ui'
import { isDemo } from '../lib/mode'
import { focusPageHeading } from '../lib/pageHeading'
import './Sheet.css'

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), ' +
  'textarea:not([disabled]), summary, [tabindex]:not([tabindex="-1"])'

/**
 * A task opened over a page (design direction 4.1, 4.3): a modal sheet 560 px wide from the
 * right, the whole width below 720 px, with a header (title and close), a body that scrolls and
 * an optional footer. One form column; the page behind is inert and Tab is trapped.
 *
 * It lives in the shell's panel slot, like the property panel, so the page it covers can be made
 * inert without the sheet going inert with it. Without a shell (a screen rendered on its own) it
 * renders in place. Escape and a click on the scrim close it, unless `closable` is false (a
 * request is in flight and its result would have nowhere to go); the close button then says so,
 * and the shell keeps every route on this page (Back, Forward, the rail, the top bar and the search
 * shortcut) until it is closable again.
 * Opening focuses the title; so does a new `view` (one view replacing another, such as a form by its
 * result, takes the focused control with it). Closing gives focus back to what opened it, else to the page heading.
 */
export function Sheet({
  title, view, onClose, closable = true, footer, children,
}: {
  title: string
  /** Names what the sheet shows; changing it moves focus to the title. */
  view?: string
  onClose: () => void
  closable?: boolean
  footer?: ReactNode
  children: ReactNode
}) {
  const { slot, setModal, setHeld, hosted } = useContext(PanelHostContext)
  const ref = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const body = useRef<HTMLDivElement>(null)
  const titleID = useId()
  const close = useRef(onClose)
  close.current = onClose
  const allowed = useRef(closable)
  allowed.current = closable
  const waiting = hosted && !slot

  useEffect(() => {
    if (waiting) return
    const sheet = ref.current
    const candidate = document.activeElement as HTMLElement | null
    const opener = candidate && candidate !== document.body && typeof candidate.focus === 'function' ? candidate : null
    const previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    setModal(true)
    const focusable = () => Array.from(sheet?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [])
      .filter((el) => !el.closest('[hidden]') && el.getAttribute('aria-hidden') !== 'true' && !(el.closest('details:not([open])') && el.tagName !== 'SUMMARY'))
    const onKey = (event: KeyboardEvent) => {
      // Escape closes the innermost open thing only: a popover or menu opened over the sheet handles it first.
      if (event.defaultPrevented || sheet?.closest('[inert]')) return
      if (event.key === 'Escape') {
        event.preventDefault()
        if (allowed.current) close.current()
        return
      }
      if (event.key !== 'Tab') return
      const items = focusable()
      if (items.length === 0) {
        event.preventDefault()
        sheet?.focus()
        return
      }
      const first = items[0]
      const last = items[items.length - 1]
      const active = document.activeElement
      if (event.shiftKey && (active === first || active === heading.current || !sheet?.contains(active))) {
        event.preventDefault()
        last.focus()
      } else if (!event.shiftKey && (active === last || !sheet?.contains(active))) {
        event.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', onKey)
    heading.current?.focus({ preventScroll: true })
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = previousOverflow
      setModal(false)
      // The page is inert until the shell renders again, a frame or two later, and nothing inert takes focus;
      // so it is tried again each frame until it lands.
      const landed = () => document.activeElement !== null && document.activeElement !== document.body
      const back = (frames: number) => {
        if (opener?.isConnected && !opener.closest('[inert]')) opener.focus({ preventScroll: true })
        if (!landed() && frames === 0) focusPageHeading()
        if (!landed() && frames > 0) requestAnimationFrame(() => back(frames - 1))
      }
      back(10)
    }
  }, [setModal, waiting])

  useEffect(() => {
    if (closable || !setHeld) return
    setHeld(true)
    return () => setHeld(false)
  }, [closable, setHeld])

  // A new view starts at its top, with the focus on the title.
  const shownView = useRef(view)
  useEffect(() => {
    if (shownView.current === view) return
    shownView.current = view
    body.current?.scrollTo?.(0, 0)
    heading.current?.focus({ preventScroll: true })
  }, [view])

  if (waiting) return null
  const sheet = (
    <>
      <div className="sheet-scrim" aria-hidden="true" data-sheet-scrim onMouseDown={() => { if (allowed.current) close.current() }} />
      <div ref={ref} className="sheet" role="dialog" aria-modal="true" aria-labelledby={titleID} aria-describedby={isDemo ? `${titleID}-demo` : undefined} tabIndex={-1}>
        {isDemo && <DemoDialogNote id={`${titleID}-demo`} />}
        <div className="sheet-header">
          <h2 ref={heading} id={titleID} className="sheet-title" tabIndex={-1}>{title}</h2>
          <button type="button" className="sheet-close" aria-label="Close" aria-disabled={closable ? undefined : true}
            title={closable ? undefined : 'Not while the request is running'} onClick={() => { if (closable) onClose() }}>
            <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5"
              strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false"><path d="m4 4 8 8m0-8-8 8" /></svg>
          </button>
        </div>
        <div ref={body} className="sheet-body">{children}</div>
        {footer != null && <div className="sheet-footer">{footer}</div>}
      </div>
    </>
  )
  return slot ? createPortal(sheet, slot) : sheet
}
