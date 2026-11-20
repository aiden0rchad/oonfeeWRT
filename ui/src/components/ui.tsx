import { Children, isValidElement, useCallback, useEffect, useId, useRef, useState } from 'react'
import type { CSSProperties, MouseEventHandler, ReactNode, RefObject } from 'react'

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
 *  unknown (hollow ring) so colour is not the only cue either.
 *  Non-healthy states colour both dot and word; healthy states print the word
 *  in the primary text colour with a neutral dot (no green: `--good` is kept for
 *  "recovered" and passed verification). */
export type StatusTone = 'accent' | 'neutral' | 'warning' | 'critical' | 'unknown'

function statusTone(value: string): StatusTone {
  if (value === 'measured') return 'accent'
  if (value === 'online' || value === 'wireless') return 'neutral'
  if (value === 'offline' || value === 'blocked') return 'critical'
  if (value === 'pending' || value === 'ambiguous') return 'warning'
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

export function PageHeader({
  purpose,
  actions,
}: {
  purpose: string
  actions?: ReactNode
}) {
  return (
    <header className="page-header">
      <div className="page-header-copy">
        <div className="page-header-purpose">{purpose}</div>
      </div>
      {actions != null && <div className="page-header-actions">{actions}</div>}
    </header>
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

/** A hero number with its label. tabular-nums so a changing value does not
 *  make the layout jitter. */
export function Stat({
  label,
  value,
  tone,
  sub,
}: {
  label: string
  value: ReactNode
  tone?: 'good' | 'warning' | 'critical' | 'muted'
  /** A small line under the number, for what the number deliberately leaves
   *  out. A count that excludes something should say what, next to itself —
   *  an explanation two cards away does not get read. */
  sub?: ReactNode
}) {
  const colour = tone ? `var(--${tone === 'muted' ? 'text-muted' : tone})` : undefined
  return (
    <div className="ui-stat">
      <div className="ui-stat-label">{label}</div>
      <div
        className="ui-stat-value num"
        style={{ color: colour }}
      >
        {value}
      </div>
      {sub != null && (
        <div className="ui-stat-note">
          {sub}
        </div>
      )}
    </div>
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
}) {
  return (
    <button
      className="ui-button"
      data-kind={kind}
      type={type}
      form={form}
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

export function TextAreaField({
  label,
  ...props
}: { label: string } & React.ComponentPropsWithRef<'textarea'>) {
  return (
    <label style={{ display: 'block' }}>
      <div style={{ fontSize: 12, color: 'var(--text-secondary)', marginBottom: 4 }}>
        {label}
      </div>
      <textarea
        rows={5}
        {...props}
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
 *  unreliable from the keyboard. */
export function Unknown({ why }: { why: string }) {
  const [open, setOpen] = useState(false)
  return (
    <span className="unknown-value">
      <button
        type="button"
        className="unknown-value-trigger"
        title={why}
        aria-label={`Unknown: ${why}`}
        aria-expanded={open}
        onClick={() => setOpen(true)}
        onFocus={() => setOpen(true)}
        onBlur={() => setOpen(false)}
        onMouseEnter={() => setOpen(true)}
        onMouseLeave={() => setOpen(false)}
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault()
            setOpen(false)
            event.currentTarget.blur()
          }
        }}
      >
        —
      </button>
      {open && (
        <span className="unknown-value-tooltip" role="tooltip">
          {why}
        </span>
      )}
    </span>
  )
}

export type NoticeTone = 'warning' | 'critical' | 'accent'

/** Nonmodal details that stay out of the document flow. A mouse-opened panel
 *  dismisses when the pointer leaves; keyboard and touch activation persist
 *  until an explicit close, Escape, or an outside press. */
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
  children: ReactNode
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

  useEffect(() => {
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
      onPointerLeave={(event) => {
        if (event.pointerType === 'mouse' && openMode.current === 'mouse') close()
      }}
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
        <div className="details-popover-content">{children}</div>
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

/** Slide-over detail panel — 370px, enters from the right (UI-SPEC §1). */
export function SlideOver({
  title,
  onClose,
  children,
}: {
  title: ReactNode
  onClose: () => void
  children: ReactNode
}) {
  const ref = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  const titleID = useId()
  close.current = onClose

  useEffect(() => {
    const panel = ref.current
    const candidate = document.activeElement as (Element & { focus?: () => void }) | null
    const previous = candidate && typeof candidate.focus === 'function' ? candidate : null
    const previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    const focusable = () => Array.from(panel?.querySelectorAll<HTMLElement>(
      'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), ' +
      'textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
    ) ?? []).filter((el) => !el.hidden && el.getAttribute('aria-hidden') !== 'true')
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
      if (e.shiftKey && (active === first || !panel?.contains(active))) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && (active === last || !panel?.contains(active))) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', onKey)
    const items = focusable()
    ;(items[0] ?? panel)?.focus()
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = previousOverflow
      if (previous?.isConnected) previous.focus?.()
    }
  }, [])

  return (
    <>
      <div
        aria-hidden="true"
        data-slideover-backdrop
        onMouseDown={() => close.current()}
        style={{
          position: 'fixed',
          // Below the top bar, like the panel: the breadcrumb ("Devices / name") stays a working link while the panel is open.
          // The shell publishes the bar's real bottom edge; it is taller than 48 px when a narrow title wraps.
          inset: 'var(--app-topbar-offset, var(--app-topbar-height)) 0 0 0',
          zIndex: 19,
          background: 'var(--scrim)',
        }}
      />
      <div
        ref={ref}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleID}
        style={{
          position: 'fixed',
          top: 'var(--app-topbar-offset, var(--app-topbar-height))',
          right: 0,
          bottom: 0,
          width: 'min(370px, 100vw)',
          background: 'var(--surface-1)',
          borderLeft: '1px solid var(--border)',
          overflowY: 'auto',
          zIndex: 20,
        }}
      >
        <header
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            padding: '12px 14px',
            borderBottom: '1px solid var(--border)',
            position: 'sticky',
            top: 0,
            background: 'var(--surface-1)',
          }}
        >
          <strong id={titleID} style={{ fontSize: 13 }}>{title}</strong>
          <button
            className="ui-slideover-close"
            onClick={() => close.current()}
            aria-label="Close"
            style={{
              background: 'none',
              border: 'none',
              color: 'var(--text-secondary)',
              cursor: 'pointer',
              fontSize: 18,
              lineHeight: 1,
            }}
          >
            ×
          </button>
        </header>
        <div style={{ padding: 14, display: 'grid', gap: 14 }}>{children}</div>
      </div>
    </>
  )
}

/** A label/value row inside a slide-over. */
export function Prop({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div style={{ display: 'flex', justifyContent: 'space-between', gap: 12 }}>
      <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>{label}</span>
      <span style={{ fontSize: 12, fontWeight: 500, textAlign: 'right' }}>
        {children}
      </span>
    </div>
  )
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
