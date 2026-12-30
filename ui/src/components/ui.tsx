import { Children, isValidElement, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { CSSProperties, MouseEventHandler, ReactNode, Ref, RefObject } from 'react'
import { flushSync } from 'react-dom'
import { isDemo } from '../lib/mode'

/** The demo never takes a secret: every password, passphrase, token or private-key field is switched off and says why. */
const demoSecret = { disabled: true, value: '', placeholder: 'Switched off in the demo', title: 'The demo never takes a password, key or token.' }

/** The page's demo notice, repeated where a modal panel or sheet covers it. Its id is the dialog's description. */
export function DemoDialogNote({ id }: { id: string }) {
  return <p id={id} className="app-demo-notice app-demo-notice-compact" role="note">
    <strong>Demo with made-up data.</strong> Never type a real password, key or token here.
  </p>
}

/** Copies an element's text: the clipboard API, else the selection fallback. Returns what to tell the reader. */
export async function copyText(block: HTMLElement): Promise<string> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(block.textContent ?? '')
      return 'Copied'
    }
  } catch {
    // Plain HTTP and denied clipboard access use the selection fallback.
  }
  try {
    const selection = window.getSelection()
    const range = document.createRange()
    range.selectNodeContents(block)
    selection?.removeAllRanges()
    selection?.addRange(range)
    if (selection && document.execCommand('copy')) return 'Copied'
  } catch {
    // Keep the block selected for a keyboard copy when permission is denied.
  }
  return 'Press Ctrl/Cmd+C to copy'
}

export function CopyButton({ target, label }: { target: RefObject<HTMLElement | null>; label: string }) {
  const [message, setMessage] = useState('')
  const copy = async () => {
    const block = target.current
    if (!block) return
    setMessage(await copyText(block))
  }
  return <div className="copy-control">
    <Button aria-label={label} onClick={copy}>Copy</Button>
    <span aria-live="polite">{message}</span>
  </div>
}

/** State as a dot and a word (design direction 3.1). The dot is never the only
 *  signal: the word always ships alongside, and the dot's shape differs for
 *  unknown (hollow ring) and paused (two bars) so colour is not the only cue
 *  either. Non-healthy states colour both dot and word; healthy states print
 *  the word in the primary text colour with a neutral dot (no green: `--good`
 *  is kept for "recovered" and passed verification). Paused is an operator's
 *  choice, not a fault, so it is uncoloured. */
export type StatusTone = 'accent' | 'neutral' | 'warning' | 'critical' | 'paused' | 'unknown'

function statusTone(value: string): StatusTone {
  if (value === 'measured') return 'accent'
  if (value === 'online' || value === 'wireless') return 'neutral'
  if (value === 'offline' || value === 'blocked') return 'critical'
  if (value === 'pending' || value === 'ambiguous') return 'warning'
  if (value === 'paused') return 'paused'
  return 'unknown'
}

/** `word` replaces the printed value and `tone` the one derived from it, for a state with its own vocabulary. */
export function Status({ value, word, tone }: { value: string; word?: string; tone?: StatusTone }) {
  return (
    <span className="ui-status" data-tone={tone ?? statusTone(value)}>
      <span className="ui-status-dot" aria-hidden />
      <span className="ui-status-word">{word ?? value}</span>
    </span>
  )
}

export function Card({
  title,
  actions,
  children,
  pad = true,
}: {
  title?: ReactNode
  actions?: ReactNode
  children: ReactNode
  pad?: boolean
}) {
  return (
    <section className="ui-card">
      {title && (
        <header className="ui-card-header">
          <span style={{ minWidth: 0, overflowWrap: 'anywhere' }}>{title}</span>
          {actions}
        </header>
      )}
      <div className="ui-card-body" data-padded={pad}>{children}</div>
    </section>
  )
}

export function Button({
  children,
  onClick,
  kind = 'default',
  disabled,
  type = 'button',
  style,
  'aria-label': ariaLabel,
  'aria-describedby': ariaDescribedBy,
  'aria-pressed': ariaPressed,
  'aria-disabled': ariaDisabled,
  form,
  'data-focus': dataFocus,
  ref,
}: {
  children: ReactNode
  onClick?: MouseEventHandler<HTMLButtonElement>
  kind?: 'default' | 'primary'
  disabled?: boolean
  type?: 'button' | 'submit'
  style?: CSSProperties
  'aria-label'?: string
  'aria-describedby'?: string
  'aria-pressed'?: boolean
  /** A control that stays focusable while it cannot act; the caller keeps its own click guard. */
  'aria-disabled'?: boolean
  /** The id of the form a submit button outside it belongs to (a panel or sheet footer). */
  form?: string
  /** A key the caller finds the button by to move focus to it after a re-render. */
  'data-focus'?: string
  /** React 19 passes `ref` as an ordinary prop; the caller moves focus to the button with it. */
  ref?: Ref<HTMLButtonElement>
}) {
  return (
    <button
      ref={ref}
      className="ui-button"
      data-kind={kind}
      type={type}
      form={form}
      data-focus={dataFocus}
      aria-label={ariaLabel}
      aria-describedby={ariaDescribedBy}
      aria-pressed={ariaPressed}
      aria-disabled={ariaDisabled}
      onClick={onClick}
      disabled={disabled}
      style={style}
    >
      {children}
    </button>
  )
}

// React 19 passes `ref` through as an ordinary prop on function components, so
// the spread below forwards it without forwardRef. The type has to say so.
export function Field({
  label,
  style,
  ...props
}: { label: string } & React.ComponentPropsWithRef<'input'>) {
  return (
    <label style={{ display: 'block' }}>
      <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
        {label}
      </div>
      <input
        {...props}
        {...(isDemo && props.type === 'password' ? demoSecret : {})}
        style={{
          width: '100%',
          height: 36,
          padding: '0 10px',
          borderRadius: 6,
          background: 'var(--surface-0)',
          border: '1px solid var(--border-strong)',
          color: 'var(--text-primary)',
          fontSize: 13,
          ...style,
        }}
      />
    </label>
  )
}

/** `secret` marks a private key or similar: switched off in the demo. */
export function TextAreaField({
  label,
  secret = false,
  ...props
}: { label: string; secret?: boolean } & React.ComponentPropsWithRef<'textarea'>) {
  return (
    <label style={{ display: 'block' }}>
      <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
        {label}
      </div>
      <textarea
        rows={5}
        {...props}
        {...(isDemo && secret ? demoSecret : {})}
        style={{
          width: '100%',
          padding: '8px 10px',
          borderRadius: 6,
          resize: 'vertical',
          background: 'var(--surface-0)',
          border: '1px solid var(--border-strong)',
          color: 'var(--text-primary)',
          fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
          fontSize: 12,
        }}
      />
    </label>
  )
}

/** Shown wherever a value is genuinely unknown, so an empty cell can never be
 *  mistaken for a zero. The reason is exposed to assistive technology and by a
 *  focus/click tooltip; `title` alone would be unreachable on touch and
 *  unreliable from the keyboard. `inline` prints the reason as text instead,
 *  for panels, where there is room and a dash would hide it. `label` replaces
 *  the dash where the words themselves say what is unknown ("Band unknown"). */
export function Unknown({ why, inline = false, label }: { why: string; inline?: boolean; label?: string }) {
  if (inline) return <span className="unknown-inline">{why}</span>
  return <Explained label={label ?? 'Unknown'} why={why}>{label ?? '—'}</Explained>
}

/** A short value whose explanation opens on hover, focus or a tap, as Unknown's reason does. `label` is the value in
 *  words, for the accessible name "label: why"; `inferred` marks a guess (the controller's inferred client type), which
 *  keeps the primary text colour and a dashed underline instead of the unknown's muted dotted one, and prints the label
 *  at the head of the explanation, since in a narrow cell the value itself can be cut short. The explanation is placed
 *  beside its trigger and stays open while the trigger has focus or the pointer is over the trigger or the explanation
 *  (with a short grace to cross the gap between them). Escape closes one layer: an explanation open by focus takes the
 *  key whole, so focus stays on its trigger and nothing around it (a row, a panel, a filter) also closes; one open by
 *  hover alone takes it only when no other control has focus, else the focused layer closes first. */
export function Explained({ label, why, inferred = false, children }: { label: string; why: string; inferred?: boolean; children: React.ReactNode }) {
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const [dismissed, setDismissed] = useState(false)
  const open = (hovered || focused) && !dismissed
  const trigger = useRef<HTMLButtonElement>(null)
  const bubble = useRef<HTMLSpanElement>(null)
  const state = useRef({ hovered, focused })
  state.current = { hovered, focused }
  const hover = useHoverDismiss(open, () => state.current.hovered && !state.current.focused, () => setHovered(false))
  useEffect(() => {
    if (!open) return
    // On the document in the capture phase, so it runs before any handler in the page.
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      const active = document.activeElement
      const ownFocus = active === trigger.current
      if (!ownFocus && active && active !== document.body) return
      event.preventDefault()
      event.stopPropagation()
      setDismissed(true)
    }
    document.addEventListener('keydown', onKey, true)
    return () => document.removeEventListener('keydown', onKey, true)
  }, [open])
  useAnchoredPanel(open, trigger, bubble, () => setDismissed(true))
  return (
    <span className="unknown-value" data-inferred={inferred || undefined} onPointerEnter={hover.onPointerEnter} onPointerLeave={hover.onPointerLeave}>
      <button
        ref={trigger}
        type="button"
        className="unknown-value-trigger"
        aria-label={`${label}: ${why}`}
        aria-expanded={open}
        onClick={() => { setFocused(true); setDismissed(false) }}
        onFocus={() => { setFocused(true); setDismissed(false) }}
        onBlur={() => setFocused(false)}
        onMouseEnter={() => { setHovered(true); setDismissed(false) }}
      >
        {children}
      </button>
      {open && (
        <span ref={bubble} className="unknown-value-tooltip" role="tooltip">
          {inferred && <strong className="unknown-value-tooltip-label">{label}. </strong>}
          {why}
        </span>
      )}
    </span>
  )
}

export type NoticeTone = 'warning' | 'critical' | 'accent'

/** Places an open fixed-position panel beside the control that opened it: below it, or above it when there is no
 *  room below, else on the side with more room, its height capped to that room; started at the trigger's left and
 *  held 8 px inside the window. Follows the trigger when anything scrolls or resizes, and stays inside the window
 *  while it does. When the trigger scrolls out of sight (out of the window, or out of a scrolling box that clips it)
 *  `onAway` runs, so the panel closes rather than float over content it no longer explains. Writes `--anchor-top`,
 *  `--anchor-left` and `--anchor-max-height` and `data-placement` on the panel. Call after the effect that shows the
 *  panel. */
export function useAnchoredPanel(open: boolean, trigger: RefObject<HTMLElement | null>, panel: RefObject<HTMLElement | null>,
  onAway: (cover: Element | null) => void) {
  const away = useRef(onAway)
  away.current = onAway
  useLayoutEffect(() => {
    const el = panel.current
    if (!open || !el) return
    const GAP = ANCHOR_GAP
    const MARGIN = 8
    const place = () => {
      const button = trigger.current
      const anchor = button?.getBoundingClientRect()
      if (!button || !anchor || el.offsetWidth === 0) return
      const vw = document.documentElement.clientWidth
      const vh = window.innerHeight
      const sight = hiddenBy(button, el, anchor, vw, vh)
      if (sight !== 'shown') {
        away.current(sight === 'clipped' ? null : sight)
        return
      }
      const style = getComputedStyle(el)
      const height = el.scrollHeight + parseFloat(style.borderTopWidth) + parseFloat(style.borderBottomWidth)
      const roomBelow = vh - MARGIN - (anchor.bottom + GAP)
      const roomAbove = anchor.top - GAP - MARGIN
      const below = height <= roomBelow || (height > roomAbove && roomBelow >= roomAbove)
      // A trigger partly out of the window leaves less than the panel's own minimum: the panel then keeps to the
      // window edge instead of following the trigger off it.
      const room = Math.max(Math.min(height, MIN_ANCHOR_ROOM), below ? roomBelow : roomAbove)
      const shown = Math.min(height, room, vh - 2 * MARGIN)
      const wanted = below ? anchor.bottom + GAP : anchor.top - GAP - shown
      const top = Math.max(MARGIN, Math.min(vh - MARGIN - shown, wanted))
      const left = Math.max(MARGIN, Math.min(vw - MARGIN - el.offsetWidth, anchor.left))
      el.style.setProperty('--anchor-top', `${Math.round(top)}px`)
      el.style.setProperty('--anchor-left', `${Math.round(left)}px`)
      el.style.setProperty('--anchor-max-height', `${Math.floor(Math.min(room, vh - 2 * MARGIN))}px`)
      el.dataset.placement = below ? 'below' : 'above'
    }
    place()
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(place)
    observer?.observe(el)
    return () => {
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
      observer?.disconnect()
    }
  }, [open, panel, trigger])
}

/** The space between a trigger and its panel. */
const ANCHOR_GAP = 6
/** The least height a panel is given when the trigger is near a window edge: room for its heading and Close. */
const MIN_ANCHOR_ROOM = 120
/** How long a mouse-opened panel waits, after the pointer leaves, for it to come back (crossing the gap). */
export const HOVER_DISMISS_GRACE_MS = 300

/** Whether any part of the trigger can be seen: inside the window and inside every scrolling box that clips it, up to
 *  and including a fixed ancestor (a sheet, a docked panel), whose own overflow clips too; nothing above a fixed box
 *  scrolls it. And not wholly covered there: a table's sticky header (or the page's own bar) can sit over a trigger
 *  whose box still meets the scroll box, so points of the part left are probed for what is drawn on top, a pixel in
 *  from each edge as well as the middle, so a thin strip left uncovered still counts. Only the trigger itself, or the
 *  panel it opened, counts as the trigger showing. Returns 'shown', 'clipped' (scrolled out of a box or the window),
 *  or the element drawn over it. */
function hiddenBy(button: HTMLElement, panel: HTMLElement, anchor: DOMRect, vw: number, vh: number): 'shown' | 'clipped' | Element {
  const { top, bottom, left, right } = visiblePart(button, anchor, vw, vh)
  if (bottom <= top || right <= left) return 'clipped'
  // No layout to probe (a test DOM): the boxes above are all there is to go on.
  if (typeof document.elementFromPoint !== 'function') return 'shown'
  const inset = (from: number, to: number) => to - from > 2 ? [from + 1, (from + to) / 2, to - 1] : [(from + to) / 2]
  let cover: Element | null = null
  for (const y of inset(top, bottom)) {
    for (const x of inset(left, right)) {
      const hit = document.elementFromPoint(x, y)
      if (!hit || button.contains(hit) || panel.contains(hit)) return 'shown'
      cover ??= hit
    }
  }
  return cover ?? 'clipped'
}

/** The part of `rect` (the box of `el`, or of what it anchors) left inside the window and inside every box that clips
 *  `el`, up to and including a fixed ancestor, whose own overflow clips too; nothing above a fixed box scrolls it.
 *  Empty (bottom <= top or right <= left) when none is. */
function visiblePart(el: HTMLElement, rect: DOMRect, vw: number, vh: number) {
  let top = Math.max(rect.top, 0)
  let left = Math.max(rect.left, 0)
  let bottom = Math.min(rect.bottom, vh)
  let right = Math.min(rect.right, vw)
  for (let box = el.parentElement; box && box !== document.body; box = box.parentElement) {
    const style = getComputedStyle(box)
    if (style.overflowX !== 'visible' || style.overflowY !== 'visible') {
      const clip = box.getBoundingClientRect()
      top = Math.max(top, clip.top)
      left = Math.max(left, clip.left)
      bottom = Math.min(bottom, clip.bottom)
      right = Math.min(right, clip.right)
    }
    if (style.position === 'fixed') break
  }
  return { top, bottom, left, right }
}

/** Dismisses a mouse-opened panel when the pointer leaves its region, after a short grace so the pointer can cross
 *  the gap between the trigger and the panel. Coming back within the grace keeps it open. */
export function useHoverDismiss(open: boolean, mouseOpened: () => boolean, close: () => void) {
  const timer = useRef<number | undefined>(undefined)
  const cancel = useCallback(() => {
    window.clearTimeout(timer.current)
    timer.current = undefined
  }, [])
  useEffect(() => {
    if (!open) cancel()
    return cancel
  }, [cancel, open])
  return {
    onPointerEnter: cancel,
    onPointerLeave: (event: { pointerType: string }) => {
      if (event.pointerType !== 'mouse' || !mouseOpened()) return
      cancel()
      timer.current = window.setTimeout(() => {
        timer.current = undefined
        if (mouseOpened()) close()
      }, HOVER_DISMISS_GRACE_MS)
    },
  }
}

/** Closes a panel whose trigger went out of sight. Focus inside the panel goes back to the trigger when it can be
 *  seen. Drawn over (a sticky header), the trigger is first moved just clear of what covers it, so its focus ring
 *  shows. Scrolled out of its box, it is not scrolled back, which would undo the scroll the reader just made: focus
 *  goes instead to the nearest control in sight around it (the same row or section first), as it does when a bar
 *  still covers the trigger after the move. Only with no control in sight does an unseen trigger take focus. */
export function closeOutOfSight(panel: RefObject<HTMLElement | null>, trigger: RefObject<HTMLElement | null>,
  close: () => void, cover: Element | null) {
  const shown = panel.current
  const hadFocus = !!shown?.contains(document.activeElement)
  // Closed at once, so the panel, still placed for where the trigger was, is not what the checks below find drawn
  // over the trigger once it has moved.
  flushSync(close)
  const button = trigger.current
  if (!hadFocus || !button) return
  if (cover) {
    revealFrom(button, cover)
    // Its middle clear of the bar, not merely a strip of it, and focus taken, so the ring is seen.
    if (seen(button, false)) {
      button.focus({ preventScroll: true })
      if (document.activeElement === button) return
    }
  }
  if (!focusNearestInSight(button, shown)) button.focus({ preventScroll: true })
}

const FOCUSABLE = 'button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

/** Whether a control can be seen whole (`whole`) or at least at its middle: its box, or its middle point, inside the
 *  window and every box that clips it, and not drawn over there: whole, at its middle and a pixel in from the middle
 *  of each edge (a sticky header over one edge is not whole); in part, at its middle. A sliver at a clip's edge is
 *  neither. */
function seen(el: HTMLElement, whole: boolean) {
  const r = el.getBoundingClientRect()
  if (r.width <= 0 || r.height <= 0) return false
  const v = visiblePart(el, r, document.documentElement.clientWidth, window.innerHeight)
  const [x, y] = [(r.left + r.right) / 2, (r.top + r.bottom) / 2]
  const fits = whole
    ? v.top <= r.top + 0.5 && v.left <= r.left + 0.5 && v.bottom >= r.bottom - 0.5 && v.right >= r.right - 0.5
    : x > v.left && x < v.right && y > v.top && y < v.bottom
  if (!fits) return false
  // No layout to probe (a test DOM): the boxes are all there is to go on.
  if (typeof document.elementFromPoint !== 'function') return true
  const points = whole
    ? [[x, y], [x, r.top + 1], [x, r.bottom - 1], [r.left + 1, y], [r.right - 1, y]]
    : [[x, y]]
  return points.every(([px, py]) => {
    const hit = document.elementFromPoint(px, py)
    return !hit || el.contains(hit)
  })
}

/** Focuses the focusable control in sight closest to `from`, looked for in its innermost ancestor that holds one: its
 *  row, then its section, out to the page. A control seen whole is preferred anywhere to one seen only in part, and
 *  one of which only a sliver shows never takes focus, so the reader sees the control and its ring. Nothing in the
 *  closed `panel` counts. False when no control took focus. */
function focusNearestInSight(from: HTMLElement, panel: HTMLElement | null): boolean {
  const origin = from.getBoundingClientRect()
  const middle = (origin.top + origin.bottom) / 2
  const scopes: HTMLElement[][] = []
  for (let scope = from.parentElement; scope; scope = scope.parentElement) {
    scopes.push(Array.from(scope.querySelectorAll<HTMLElement>(FOCUSABLE))
      .filter((el) => el !== from && !panel?.contains(el) && !el.closest('[inert], [hidden]'))
      .map((el) => {
        const r = el.getBoundingClientRect()
        return { el, distance: Math.abs((r.top + r.bottom) / 2 - middle) }
      })
      .sort((a, b) => a.distance - b.distance)
      .map(({ el }) => el))
    if (scope === document.body) break
  }
  for (const whole of [true, false]) {
    for (const candidates of scopes) {
      for (const el of candidates) {
        if (!seen(el, whole)) continue
        el.focus({ preventScroll: true })
        if (document.activeElement === el) return true
      }
    }
  }
  return false
}

/** Scrolls the box that scrolls `button` by just enough to bring it out from under `cover`, or rather from under the
 *  fixed or sticky bar `cover` belongs to. */
function revealFrom(button: HTMLElement, cover: Element) {
  let bar: Element = cover
  for (let el: Element | null = cover; el && el !== document.body; el = el.parentElement) {
    const position = getComputedStyle(el).position
    if (position === 'fixed' || position === 'sticky') {
      bar = el
      break
    }
  }
  const b = bar.getBoundingClientRect()
  const t = button.getBoundingClientRect()
  // A bar over the trigger's top: the content moves down below it; a bar over its bottom: up above it.
  const dy = b.top <= t.top ? -(b.bottom - t.top + ANCHOR_GAP) : t.bottom - b.top + ANCHOR_GAP
  let box: HTMLElement | null = button.parentElement
  while (box && box !== document.body &&
    !(/(auto|scroll)/.test(getComputedStyle(box).overflowY) && box.scrollHeight > box.clientHeight)) box = box.parentElement
  const scroller = !box || box === document.body ? document.scrollingElement : box
  scroller?.scrollBy({ top: dy })
}

/** Nonmodal details that stay out of the document flow. A mouse-opened panel
 *  dismisses when the pointer leaves (after a grace for crossing the gap);
 *  keyboard and touch activation persist until an explicit close, Escape, an
 *  outside press, or the trigger scrolling out of sight. `children` may be a
 *  function given the panel's close, for an action in the panel that opens
 *  something of its own (a confirmation) and must not leave the panel over it. */
export function DetailsPopover({
  triggerLabel,
  openTriggerLabel = triggerLabel,
  triggerAriaLabel = triggerLabel,
  openTriggerAriaLabel = openTriggerLabel,
  title,
  children,
  className = '',
  panelClassName = '',
}: {
  triggerLabel: string
  openTriggerLabel?: string
  triggerAriaLabel?: string
  openTriggerAriaLabel?: string
  title: string
  children: ReactNode | ((close: () => void) => ReactNode)
  className?: string
  panelClassName?: string
}) {
  const [open, setOpen] = useState(false)
  const regionRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const closeRef = useRef<HTMLButtonElement>(null)
  const openMode = useRef<'mouse' | 'persistent' | null>(null)
  const pointerType = useRef('')
  const focusPanelOnOpen = useRef(false)
  const panelID = useId()
  const titleID = useId()
  const supportsPopover = typeof HTMLElement !== 'undefined' &&
    typeof HTMLElement.prototype.showPopover === 'function'

  const close = useCallback((restoreFocus = false) => {
    setOpen(false)
    openMode.current = null
    pointerType.current = ''
    focusPanelOnOpen.current = false
    if (restoreFocus) window.requestAnimationFrame(() => triggerRef.current?.focus())
  }, [])

  // A layout effect, so the panel is shown, then placed beside its trigger, before it is painted.
  useLayoutEffect(() => {
    try {
      if (open) panelRef.current?.showPopover?.()
      else panelRef.current?.hidePopover?.()
    } catch {
      // `hidden` remains the fallback where the Popover API is unavailable.
    }
    if (open && focusPanelOnOpen.current) {
      focusPanelOnOpen.current = false
      window.requestAnimationFrame(() => closeRef.current?.focus())
    }
  }, [open])
  useAnchoredPanel(open, triggerRef, panelRef, (cover) => closeOutOfSight(panelRef, triggerRef, close, cover))
  const hover = useHoverDismiss(open, () => openMode.current === 'mouse', close)

  useEffect(() => {
    if (!open) return
    const onPointerDown = (event: PointerEvent) => {
      if (!regionRef.current?.contains(event.target as Node)) close()
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      event.preventDefault()
      event.stopPropagation()
      close(true)
    }
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [close, open])

  return (
    <div
      ref={regionRef}
      className={`details-popover ${className}`.trim()}
      onPointerEnter={hover.onPointerEnter}
      onPointerLeave={hover.onPointerLeave}
    >
      <button
        ref={triggerRef}
        type="button"
        className="details-popover-trigger"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={panelID}
        aria-label={open ? openTriggerAriaLabel : triggerAriaLabel}
        onPointerDown={(event) => { pointerType.current = event.pointerType }}
        onClick={(event) => {
          if (open) {
            close()
            return
          }
          const keyboard = event.detail === 0
          const persistent = keyboard || pointerType.current !== 'mouse'
          openMode.current = persistent ? 'persistent' : 'mouse'
          focusPanelOnOpen.current = keyboard
          pointerType.current = ''
          setOpen(true)
        }}
      >
        {open ? openTriggerLabel : triggerLabel}
      </button>
      <div
        ref={panelRef}
        id={panelID}
        className={`details-popover-panel ${panelClassName}`.trim()}
        role="dialog"
        aria-modal="false"
        aria-labelledby={titleID}
        popover={supportsPopover ? 'manual' : undefined}
        hidden={!supportsPopover && !open}
        onFocusCapture={() => { openMode.current = 'persistent' }}
      >
        <div className="details-popover-heading">
          <strong id={titleID}>{title}</strong>
          <button
            ref={closeRef}
            type="button"
            className="details-popover-close"
            aria-label={`Close ${title}`}
            onClick={() => close(true)}
          >
            ×
          </button>
        </div>
        <div className="details-popover-content">{typeof children === 'function' ? children(() => close()) : children}</div>
      </div>
    </div>
  )
}

/** Authored progressive disclosure. Consequences, affected components, and
 *  actions stay visible. Supplemental information and explicitly opted-in
 *  warning guidance may use a nonmodal popover; critical and active plans stay
 *  inline. */
export function Notice({
  tone = 'warning',
  component,
  summary,
  details,
  defaultOpen = false,
  compact = false,
  actions,
  closedLabel = 'More information',
  openLabel = 'Hide information',
  popoverDetails = false,
  alwaysOpen = false,
}: {
  tone?: NoticeTone
  component: string
  summary: ReactNode
  details: ReactNode
  defaultOpen?: boolean
  /** Use for routine guidance and non-blocking conditions. Consent, retry,
   *  acknowledgement, active-operation and critical notices stay standard. */
  compact?: boolean
  actions?: ReactNode
  closedLabel?: string
  openLabel?: string
  /** Move supplemental detail into a nonmodal popover. The summary, severity,
   *  and actions remain visible. Critical notices and active plans stay inline. */
  popoverDetails?: boolean
  /** The details are part of the notice and are drawn in place, with no
   *  disclosure to close. For safety notices in the apply flow, whose full text
   *  must stay on screen. */
  alwaysOpen?: boolean
}) {
  const [inlineOpen, setInlineOpen] = useState(defaultOpen)
  const detailsID = useId()
  const toneLabel = tone === 'accent' ? 'Information' : tone === 'critical' ? 'Critical' : 'Warning'
  const visibleToneLabel = compact && tone === 'accent' ? 'Info' : toneLabel
  const popover = popoverDetails && tone !== 'critical' && !defaultOpen &&
    !bannerHasAction(details)

  useEffect(() => {
    setInlineOpen(defaultOpen)
  }, [defaultOpen])

  return (
    <div
      className="notice"
      data-tone={tone}
      data-compact={compact ? 'true' : undefined}
      data-actions={actions != null ? 'true' : undefined}
      role="group"
      aria-label={`${toneLabel}: ${component}`}
    >
      <div className="notice-context">
        <span>{visibleToneLabel}</span>
        <span aria-hidden="true">·</span>
        <span>{component}</span>
      </div>
      <div className="notice-summary">{summary}</div>
      {alwaysOpen ? (
        <div className="notice-inline-details notice-details-static">{details}</div>
      ) : !popover ? (
        <details
          className="notice-disclosure"
          data-mode="inline"
          open={inlineOpen}
          onToggle={(event) => setInlineOpen(event.currentTarget.open)}
        >
          <summary aria-controls={detailsID} aria-expanded={inlineOpen}>
            {inlineOpen ? openLabel : closedLabel}
          </summary>
          <div id={detailsID} className="notice-inline-details">{details}</div>
        </details>
      ) : (
        <DetailsPopover
          className="notice-disclosure"
          panelClassName="notice-details"
          triggerLabel={closedLabel}
          openTriggerLabel={openLabel}
          triggerAriaLabel={closedLabel === 'More information'
            ? `More information about ${component}` : closedLabel}
          openTriggerAriaLabel={openLabel === 'Hide information'
            ? `Hide information about ${component}` : openLabel}
          title={`${toneLabel}: ${component}`}
        >
          {details}
        </DetailsPopover>
      )}
      {actions != null && <div className="notice-actions">{actions}</div>}
    </div>
  )
}

/** Long passive banners collapse automatically. A prompt with any control stays
 *  open so acknowledgement or recovery actions are never hidden. Native
 *  details/summary preserves keyboard and expanded-state semantics. */
export function Banner({
  tone = 'warning',
  children,
  expanded = false,
}: {
  tone?: 'warning' | 'critical' | 'accent'
  children: ReactNode
  /** Never collapse, however long. For safety text that must be read in full. */
  expanded?: boolean
}) {
  const colour = tone === 'accent' ? 'var(--accent)' : `var(--${tone})`
  const text = bannerText(children).replace(/\s+/g, ' ').trim()
  const collapsible = !expanded && text.length > 260 && !bannerHasAction(children)
  return (
    <div
      style={{
        borderColor: colour,
        borderStyle: 'solid',
        borderWidth: '1px 1px 1px 3px',
        borderRadius: 6,
        padding: '8px 12px',
        fontSize: 12,
        color: 'var(--text-primary)',
        background: 'var(--surface-1)',
      }}
    >
      {collapsible ? (
        <details className="banner-details">
          <summary style={{ cursor: 'pointer', color: 'var(--text-secondary)', overflowWrap: 'anywhere' }}>
            {truncateBannerText(text)}{' '}
            <span className="banner-details-show" style={{ color: colour, fontWeight: 600 }}>Show details</span>
            <span className="banner-details-hide" style={{ color: colour, fontWeight: 600 }}>Hide details</span>
          </summary>
          <div style={{ marginTop: 8, overflowWrap: 'anywhere' }}>{children}</div>
        </details>
      ) : children}
    </div>
  )
}

const BANNER_ACTIONS = new Set(['a', 'button', 'details', 'input', 'select', 'summary', 'textarea'])

function bannerText(node: ReactNode): string {
  return Children.toArray(node).map((child) => {
    if (typeof child === 'string' || typeof child === 'number' || typeof child === 'bigint') {
      return String(child)
    }
    if (!isValidElement<{ children?: ReactNode }>(child)) return ''
    return bannerText(child.props.children)
  }).join('')
}

function bannerHasAction(node: ReactNode): boolean {
  return Children.toArray(node).some((child) => {
    if (!isValidElement<{ children?: ReactNode; onChange?: unknown; onClick?: unknown; role?: string }>(child)) {
      return false
    }
    const { children, onChange, onClick, role } = child.props
    return child.type === Button ||
      (typeof child.type === 'string' && BANNER_ACTIONS.has(child.type)) ||
      role === 'button' || onChange != null || onClick != null || bannerHasAction(children)
  })
}

function truncateBannerText(text: string): string {
  const clipped = text.slice(0, 160)
  const boundary = clipped.lastIndexOf(' ')
  return `${clipped.slice(0, boundary > 80 ? boundary : 160).trimEnd()}…`
}

/**
 * A labelled checkbox.
 *
 * Shared rather than local because two screens now gate an irreversible action
 * behind one: applying a site model, and un-adopting a device. The second is
 * the one with no rollback armed.
 */
export function Toggle({
  label,
  on,
  onChange,
  disabled = false,
}: {
  label: string
  on: boolean
  onChange: (v: boolean) => void
  disabled?: boolean
}) {
  return (
    <label
      style={{
        display: 'flex',
        alignItems: 'center',
        gap: 6,
        fontSize: 12,
        cursor: disabled ? 'not-allowed' : 'pointer',
        marginTop: 3,
      }}
    >
      <input
        type="checkbox"
        checked={on}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
      />
      {label}
    </label>
  )
}
