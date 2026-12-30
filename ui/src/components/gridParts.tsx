import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { ReactNode, RefObject } from 'react'
import { decimal } from '../lib/format'

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled])'

/**
 * A floating panel under its trigger; a bottom sheet when `sheet` is set.
 *
 * Fixed-positioned, because the grid usually sits in a container that clips
 * (`overflow: hidden`) and a panel placed in the flow would be cut off. Escape
 * and a press outside close it and focus returns to the trigger; Escape does
 * not travel on, so it closes this panel only.
 */
export function GridPopover({
  anchor,
  label,
  sheet,
  width = 280,
  onClose,
  children,
}: {
  anchor: RefObject<HTMLElement | null>
  label: string
  sheet: boolean
  width?: number
  onClose: () => void
  children: ReactNode
}) {
  const panel = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  close.current = onClose
  const [place, setPlace] = useState<{ top: number; left: number; maxHeight: number } | null>(null)

  useLayoutEffect(() => {
    if (sheet) return
    const position = () => {
      const rect = anchor.current?.getBoundingClientRect()
      if (!rect) return
      const top = rect.bottom + 4
      const left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8))
      setPlace({ top, left, maxHeight: Math.max(160, window.innerHeight - top - 8) })
    }
    position()
    window.addEventListener('resize', position)
    window.addEventListener('scroll', position, true)
    return () => {
      window.removeEventListener('resize', position)
      window.removeEventListener('scroll', position, true)
    }
  }, [anchor, sheet, width])

  // A panel that is still positioning is `visibility: hidden`, and a hidden element cannot take focus.
  const ready = sheet || place !== null

  useEffect(() => {
    const trigger = anchor.current
    const outside = (event: MouseEvent) => {
      const target = event.target as Node | null
      if (target && (panel.current?.contains(target) || trigger?.contains(target))) return
      close.current()
    }
    document.addEventListener('mousedown', outside)
    return () => {
      document.removeEventListener('mousedown', outside)
      if (trigger?.isConnected && (panel.current === null || !document.activeElement || document.activeElement === document.body)) {
        trigger.focus()
      }
    }
  }, [anchor])

  // Opening moves focus into the panel, so Escape and Tab act on it from the first key press.
  useEffect(() => {
    if (!ready) return
    const first = panel.current?.querySelector<HTMLElement>(FOCUSABLE)
    ;(first ?? panel.current)?.focus()
  }, [ready])

  return (
    <>
      {sheet && <div className="dg-scrim" aria-hidden="true" />}
      <div
        ref={panel}
        role="dialog"
        aria-label={label}
        aria-modal={sheet || undefined}
        tabIndex={-1}
        className={sheet ? 'dg-popover dg-sheet' : 'dg-popover'}
        style={sheet ? undefined : { width, top: place?.top ?? 0, left: place?.left ?? 0, maxHeight: place?.maxHeight, visibility: place ? undefined : 'hidden' }}
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault()
            event.stopPropagation()
            close.current()
            anchor.current?.focus()
            return
          }
          if (event.key !== 'Tab') return
          const items = Array.from(panel.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [])
          if (items.length === 0) return
          const first = items[0]
          const last = items[items.length - 1]
          if (event.shiftKey && document.activeElement === first) {
            event.preventDefault()
            last.focus()
          } else if (!event.shiftKey && document.activeElement === last) {
            event.preventDefault()
            first.focus()
          }
        }}
      >
        {children}
      </div>
    </>
  )
}

/** One field of the filter chips: a single choice among counted values. */
export interface FilterField {
  /** Stable id of the field (the query-string key is a good one). */
  key: string
  /** Sentence-case name shown on the chip: "Status". */
  label: string
  /** Values with their counts. A value absent here has no matching rows. */
  options: { value: string; count: number }[]
  /** The applied value; '' when the field is not filtered. */
  selected: string
  onChange: (value: string) => void
  /** How a value reads, where the stored code is not a word ("2g" → "2.4 GHz"). Defaults to the value itself. */
  optionLabel?: (value: string) => string
}

export interface GridFilters {
  fields: FilterField[]
  /**
   * Where the counts came from. Required on purpose: a count taken from the
   * loaded page is not a count of the table, and the panel prints which it is.
   */
  counted: 'all' | 'loaded'
}

/**
 * Keep the selected option in the list even when nothing matches it.
 *
 * An option with no rows drops out of a count query, so selecting it would
 * make it disappear, leaving nothing marked above an empty grid. Showing it
 * with a zero is both the explanation and the way back out.
 */
function withSelected(options: { value: string; count: number }[], selected: string) {
  if (selected === '' || options.some((o) => o.value === selected)) return options
  return [{ value: selected, count: 0 }, ...options]
}

/**
 * Applied filters as chips, and the panel that adds or changes one.
 *
 * At list width (`narrow`) the chips collapse into one "Filter" chip that opens
 * the same panel as a bottom sheet.
 */
export function FilterChips({ filters, narrow, noun }: { filters: GridFilters; narrow: boolean; noun: string }) {
  const [open, setOpen] = useState(false)
  const trigger = useRef<HTMLButtonElement>(null)
  const done = useRef<HTMLButtonElement>(null)
  const applied = filters.fields.filter((f) => f.selected !== '')
  const clear = () => {
    for (const field of applied) field.onChange('')
  }
  // A control that is pressed and then leaves the page (a chip's ×, "Clear") must not drop focus on the document.
  const clearFromChips = () => {
    clear()
    trigger.current?.focus()
  }

  return (
    <div className="dg-chips" role="group" aria-label="Filters">
      {!narrow && applied.map((field) => (
        <span key={field.key} className="dg-chip" data-applied>
          <span>{field.label}: {field.optionLabel?.(field.selected) ?? field.selected}</span>
          <button
            type="button"
            className="dg-chip-remove"
            aria-label={`Remove filter ${field.label}: ${field.optionLabel?.(field.selected) ?? field.selected}`}
            onClick={() => { field.onChange(''); trigger.current?.focus() }}
          >
            <span aria-hidden="true">×</span>
          </button>
        </span>
      ))}
      <button
        ref={trigger}
        data-add-filter
        type="button"
        className="dg-chip"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        {/* Below 720 px the visible words are short and stay together ("Filter (2)"); hidden text after them names
          * what it filters ("Filter (2) open incidents"), so the visible phrase begins the accessible name. */}
        {narrow ? <>Filter{applied.length > 0 && ` (${decimal(applied.length)})`}<span className="dg-sr-only"> {noun}</span></> : 'Add filter'}
      </button>
      {!narrow && applied.length >= 2 && (
        <button type="button" className="dg-text-button" onClick={clearFromChips}>Clear</button>
      )}
      {open && (
        <GridPopover anchor={trigger} label="Filters" sheet={narrow} onClose={() => setOpen(false)}>
          {filters.fields.map((field) => (
            <fieldset key={field.key} className="dg-filter-field">
              <legend>{field.label}</legend>
              <FilterOption
                label="All"
                count={field.options.reduce((n, o) => n + o.count, 0)}
                active={field.selected === ''}
                onClick={() => field.onChange('')}
              />
              {withSelected(field.options, field.selected).map((option) => (
                <FilterOption
                  key={option.value}
                  label={field.optionLabel?.(option.value) ?? option.value}
                  count={option.count}
                  active={field.selected === option.value}
                  onClick={() => field.onChange(option.value)}
                />
              ))}
            </fieldset>
          ))}
          <p className="dg-popover-note">
            {filters.counted === 'all'
              ? 'Counts are over every matching row, not the page on screen.'
              : 'Counts are over the rows loaded here, which is everything this endpoint returns.'}
          </p>
          <div className="dg-popover-actions">
            {applied.length > 0 && (
              <button type="button" className="dg-text-button" onClick={() => { clear(); done.current?.focus() }}>Clear filters</button>
            )}
            <button ref={done} type="button" className="ui-button" onClick={() => { setOpen(false); trigger.current?.focus() }}>Done</button>
          </div>
        </GridPopover>
      )}
    </div>
  )
}

function FilterOption({ label, count, active, onClick }: {
  label: string
  count: number
  active: boolean
  onClick: () => void
}) {
  return (
    <button type="button" className="dg-filter-option" aria-pressed={active} onClick={onClick}>
      <span className="dg-filter-mark" aria-hidden="true">{active ? '✓' : ''}</span>
      <span className="dg-filter-value">{label}</span>
      <span className="dg-filter-count">{decimal(count)}</span>
    </button>
  )
}

/** What the column picker needs to know about a column. */
export interface PickerColumn {
  key: string
  header: string
  /** Always drawn: its checkbox is fixed. */
  locked: boolean
  visible: boolean
  /** The subject column stays first, so it has no move controls. */
  movable: boolean
}

/**
 * Show, hide and reorder columns.
 *
 * The arrows are not a lesser alternative to dragging: they are the only path
 * that works without a pointer, and the only one that can move a HIDDEN column,
 * which has no header to drag.
 */
export function ColumnPicker({ columns, onToggle, onMove, onDrop, onReset }: {
  columns: PickerColumn[]
  onToggle: (key: string, visible: boolean) => void
  onMove: (key: string, delta: -1 | 1) => void
  onDrop: (from: string, to: string) => void
  onReset: () => void
}) {
  const [open, setOpen] = useState(false)
  const trigger = useRef<HTMLButtonElement>(null)
  const dragging = useRef<string | null>(null)
  const movable = columns.filter((c) => c.movable)

  return (
    <>
      <button
        ref={trigger}
        type="button"
        className="dg-icon-button"
        aria-label="Columns"
        title="Columns"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
          <rect x="2" y="3" width="12" height="10" rx="1" />
          <path d="M6 3v10M10 3v10" />
        </svg>
      </button>
      {open && (
        <GridPopover anchor={trigger} label="Columns" sheet={false} onClose={() => setOpen(false)}>
          <ul className="dg-columns">
            {columns.map((column) => {
              const at = movable.indexOf(column)
              return (
                <li
                  key={column.key}
                  onDragOver={(event) => {
                    if (column.movable && dragging.current && dragging.current !== column.key) event.preventDefault()
                  }}
                  onDrop={(event) => {
                    event.preventDefault()
                    const from = dragging.current
                    dragging.current = null
                    if (from && column.movable) onDrop(from, column.key)
                  }}
                >
                  <span
                    className="dg-drag-handle"
                    aria-hidden="true"
                    draggable={column.movable}
                    data-movable={column.movable}
                    title={column.movable ? 'Drag to reorder' : undefined}
                    onDragStart={(event) => {
                      dragging.current = column.key
                      event.dataTransfer.effectAllowed = 'move'
                      // Firefox will not start a drag without payload.
                      event.dataTransfer.setData('text/plain', column.key)
                    }}
                    onDragEnd={() => { dragging.current = null }}
                  >
                    ⠿
                  </span>
                  <label title={column.locked ? 'This column identifies the row.' : undefined}>
                    <input
                      type="checkbox"
                      disabled={column.locked}
                      checked={column.visible}
                      onChange={(event) => onToggle(column.key, event.target.checked)}
                    />
                    <span>{column.header}</span>
                  </label>
                  {column.movable && (
                    <>
                      <MoveButton label="↑" title={`Move ${column.header} up`} disabled={at === 0} onClick={() => onMove(column.key, -1)} />
                      <MoveButton label="↓" title={`Move ${column.header} down`} disabled={at === movable.length - 1} onClick={() => onMove(column.key, 1)} />
                    </>
                  )}
                </li>
              )
            })}
          </ul>
          <div className="dg-popover-actions">
            <button type="button" className="dg-text-button" onClick={onReset}>Reset to default</button>
          </div>
        </GridPopover>
      )}
    </>
  )
}

/** One arrow in the column picker. Stays focusable at the end of its range so
 *  repeated presses do not throw the focus out of the list. */
function MoveButton({ label, title, disabled, onClick }: {
  label: string
  title: string
  disabled: boolean
  onClick: () => void
}) {
  return (
    <button
      type="button"
      className="dg-move"
      title={title}
      aria-label={title}
      aria-disabled={disabled || undefined}
      onClick={() => { if (!disabled) onClick() }}
    >
      <span aria-hidden="true">{label}</span>
    </button>
  )
}
