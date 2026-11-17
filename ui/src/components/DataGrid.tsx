import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { NARROW_QUERY, useMedia } from '../lib/media'
import { useDensity } from '../lib/density'
import type { KeyboardEvent as ReactKeyboardEvent, PointerEvent as ReactPointerEvent, ReactNode } from 'react'
import { columnVisible, moveColumn, orderColumns, toggleColumn } from '../lib/columns'
import type { ColumnPrefs } from '../lib/columns'
import { age, range, timeOfDay } from '../lib/format'
import { ColumnPicker, FilterChips } from './gridParts'
import type { GridFilters } from './gridParts'
import './DataGrid.css'

/**
 * What a column holds. It sets the minimum width, the alignment and whether
 * the value may be cut short (design direction 4.2):
 * state 84 px, MAC 148, IPv4 132, number 72, age 88, the name of another
 * object 140. Numbers and ages are right-aligned with their header; MAC and IP
 * are monospace and never truncate.
 */
export type ColumnKind = 'text' | 'state' | 'mac' | 'ip' | 'number' | 'age' | 'name'

/** Column definition for DataGrid. The FIRST column of the array is the
 *  subject: always drawn, always first, pinned, and the one flexible column. */
export interface Column<T> {
  key: string
  /** Sentence case, one line. Never empty: it also names the column in the picker. */
  header: string
  kind?: ColumnKind
  /** Starting width in px; the operator's own width replaces it. */
  width?: number
  /** Replaces the minimum of the kind. The header text + 24 px still applies. */
  minWidth?: number
  /** 1 (default) always; 2 hides while a property panel is docked beside the table; 3 hides while the table is narrower than 1024 px. */
  priority?: 1 | 2 | 3
  /** Hidden until the operator turns it on in Columns. */
  defaultHidden?: boolean
  render: (row: T) => ReactNode
  /** Sort value; omit to make the column unsortable. */
  sortBy?: (row: T) => string | number
  /** Cannot be hidden. */
  required?: boolean
}

/** A cell drawn only in list rows (below 720 px). It has no column in the
 *  table and is never offered in Columns, so it can say something a column
 *  cannot (a different second fact for a device that is not online). */
export interface ListCell<T> {
  /** Names the cell for assistive technology; the list has no visible header. */
  header: string
  render: (row: T) => ReactNode
}

/**
 * Nominal row height in px. Windowing needs to know where row N starts without
 * measuring rows 0..N-1, so the height is pinned by the line box in CSS
 * (20 + 8 + 8 = 36) and a real row is measured anyway: a 0.84 px error per row
 * is 840 px by row 1000.
 */
export const ROW_HEIGHT = 36

const OVERSCAN = 8
/** Beyond this many rows, switch to windowed rendering. Below it a plain table
 *  keeps the browser's find-in-page working over every row. */
const VIRTUALIZE_ABOVE = 150
const HEADER_HEIGHT = 32
const SUBJECT_MIN = 180
const RESIZE_STEP = 16
const PAGE_SIZES = [50, 100, 250, 500]
const KIND_MIN: Record<ColumnKind, number> = { text: 72, state: 84, mac: 148, ip: 132, number: 72, age: 88, name: 140 }
const KIND_WIDTH: Record<ColumnKind, number> = { text: 160, state: 96, mac: 148, ip: 132, number: 88, age: 96, name: 160 }

const CONTROLS =
  'a[href], button, input, select, textarea, summary, [role="button"], [role="link"], [contenteditable="true"]'

function isEntryControl(el: Element): boolean {
  return el.matches('input:not([type="checkbox"]):not([type="radio"]), select, textarea, [contenteditable="true"]')
}

/** A row action must not steal a click or key intended for a control in one of its cells. */
function isInteractiveDescendant(target: EventTarget | null, row: HTMLElement): boolean {
  if (!(target instanceof Element) || target === row) return false
  return target.closest(CONTROLS) != null
}

export interface GridStatus {
  /** The first load of this query is still running: nothing to show yet. */
  loading?: boolean
  /** The reason the last load failed, as the server gave it. */
  error?: string
  onRetry?: () => void
  /** When the rows on screen were loaded, epoch seconds. */
  loadedAt?: number
  /** Seconds after which those rows are stale: twice the caller's refresh interval. */
  staleAfter?: number
}

export interface GridPaging {
  total: number
  limit: number
  /** Rows before this page. */
  offset: number
  onLimit: (limit: number) => void
  /** Omit when there is no previous or next page. */
  onPrevious?: () => void
  onNext?: () => void
}

export interface DataGridProps<T> {
  rows: T[]
  columns: Column<T>[]
  rowKey: (row: T) => string
  /** Lower-case plural of what a row is ("clients"); used in the state sentences. */
  noun: string
  onRowClick?: (row: T) => void
  /** Accessible table name. */
  tableLabel?: string
  /** Rows in the whole result set. Sorting is offered only when `rows` holds all of them. */
  totalRows?: number
  /** Data rows preceding this page; used with totalRows for aria-rowindex. */
  rowOffset?: number
  /** Column visibility, order and widths. Omit both to leave columns fixed. */
  prefs?: ColumnPrefs
  onPrefsChange?: (v: ColumnPrefs) => void
  /** Toolbar, left: the count as text ("7 clients"). */
  count?: ReactNode
  filters?: GridFilters
  /** Toolbar, right: the "Filter this list" field. The caller filters its rows. */
  search?: { value: string; onChange: (value: string) => void; label?: string }
  /** Toolbar, right: an export control where the list has one. */
  exportAction?: ReactNode
  /** Toolbar, far right: the page's primary action. */
  action?: ReactNode
  /** The sentence for "nothing exists" (or "could not be checked"). */
  empty?: ReactNode
  /** At most one action under that sentence. */
  emptyAction?: ReactNode
  status?: GridStatus
  /** Footer of a paged table. */
  paging?: GridPaging
  /** Below 720 px: the cell that is the state word at the right of line one,
   *  and up to two cells that are the facts of line two. Each is the key of a
   *  column, or a `ListCell` that exists only in list rows. */
  list?: { state?: string | ListCell<T>; facts?: Array<string | ListCell<T>> }
  /** The property panel this table opens (design direction 4.3). */
  panel?: GridPanel<T>
}

export interface GridPanel<T> {
  /** Key of the row whose panel is open, or null. That row is marked, kept in view and holds the table's tab stop. */
  key: string | null
  /** The panel is docked beside the table, so priority-2 columns hide. */
  docked: boolean
  /** While a panel is open, moving the row cursor with the keyboard moves the panel to that row. */
  onFollow: (row: T) => void
  /** Escape on a row closes the open panel. */
  onClose: () => void
  /** The rows in the order drawn, for the panel's previous and next. Called when that order changes. */
  onOrder: (rows: T[]) => void
}

/**
 * The one table (design direction 4.2): toolbar, sticky header that never
 * wraps, pinned flexible subject column, rows of 36 px, footer for paged sets,
 * all five states, one tab stop with arrow keys, and two-line list rows below
 * 720 px. Rows above VIRTUALIZE_ABOVE are windowed.
 */
export function DataGrid<T>({
  rows, columns, rowKey, noun, onRowClick, tableLabel, totalRows, rowOffset = 0, prefs, onPrefsChange,
  count, filters, search, exportAction, action, empty = 'Nothing to show.', emptyAction, status, paging, list, panel,
}: DataGridProps<T>) {
  const [sort, setSort] = useState<{ key: string; dir: 1 | -1 } | null>(null)
  const [scrollTop, setScrollTop] = useState(0)
  const [scrolledX, setScrolledX] = useState(false)
  const [viewport, setViewport] = useState(600)
  const [gridWidth, setGridWidth] = useState(0)
  const [rowH, setRowH] = useState(ROW_HEIGHT)
  const [cursor, setCursor] = useState(0)
  const [labelWidths, setLabelWidths] = useState<Record<string, number>>({})
  const [localWidths, setLocalWidths] = useState<Record<string, number>>({})
  const [dragWidth, setDragWidth] = useState<{ key: string; width: number } | null>(null)
  const [tip, setTip] = useState<{ x: number; y: number; lines: string[] } | null>(null)
  const [now, setNow] = useState(() => Date.now())
  const [slow, setSlow] = useState(false)
  const scroller = useRef<HTMLDivElement>(null)
  const head = useRef<HTMLTableSectionElement>(null)
  const body = useRef<HTMLTableSectionElement>(null)
  const pendingFocus = useRef<number | null>(null)
  const tipTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const searchID = useId()
  const narrow = useMedia(NARROW_QUERY)
  // The row height is a density token: a change of density is a change of row height to measure.
  const density = useDensity()

  const customizable = prefs !== undefined && onPrefsChange !== undefined
  const effective: ColumnPrefs = prefs ?? { hidden: [], order: [] }
  const subject = columns[0]
  // The subject stays first whatever a stored order says; the rest follow it.
  const ordered = subject ? [subject, ...orderColumns(columns.slice(1), effective.order)] : []
  const tight = gridWidth > 0 && gridWidth < 1024
  const visible = ordered.filter((c) => c === subject || columnVisible(c, effective))
  const listColumn = (cell: string | ListCell<T> | undefined, key: string): Column<T> | undefined =>
    typeof cell === 'string'
      ? columns.find((c) => c.key === cell && c !== subject)
      : cell && { key, header: cell.header, render: cell.render }
  const listState = listColumn(list?.state, 'list:state')
  const shown = narrow
    ? [subject, listState, ...(list?.facts ?? []).slice(0, 2).map((cell, i) => listColumn(cell, `list:fact:${i}`))]
        .filter((c): c is Column<T> => c !== undefined)
    : visible.filter((c) => c === subject || !(tight && c.priority === 3) && !(panel?.docked && panel.key !== null && c.priority === 2))
  const slotOf = (c: Column<T>) => (c === subject ? 'face' : c === listState ? 'state' : 'fact')

  // Sorting one page of a larger set would order the page, not the set.
  const whole = totalRows == null || rows.length >= totalRows
  let view = rows
  const sortColumn = whole && sort ? columns.find((c) => c.key === sort.key) : undefined
  if (sort && sortColumn?.sortBy) {
    const by = sortColumn.sortBy
    view = [...rows].sort((a, b) => {
      const av = by(a)
      const bv = by(b)
      if (av === bv) return 0
      return (av < bv ? -1 : 1) * sort.dir
    })
  }

  // The panel's previous and next follow the rows as drawn: filtered, then sorted.
  const viewNow = useRef(view)
  viewNow.current = view
  const reportOrder = useRef(panel?.onOrder)
  reportOrder.current = panel?.onOrder
  const order = view.map(rowKey).join('\n')
  useEffect(() => { reportOrder.current?.(viewNow.current) }, [order])
  const openKey = panel?.key ?? null
  const openIndex = openKey === null ? -1 : view.findIndex((row) => rowKey(row) === openKey)

  const widths = customizable ? (effective.widths ?? {}) : localWidths
  const kindOf = (c: Column<T>): ColumnKind => c.kind ?? 'text'
  const sortable = (c: Column<T>) => whole && c.sortBy !== undefined
  const minOf = (c: Column<T>) => {
    const label = labelWidths[c.key] ?? c.header.length * 7
    const floor = c.minWidth ?? (c === subject ? SUBJECT_MIN : KIND_MIN[kindOf(c)])
    // The header text plus its padding, and room for the sort arrow, so a header never meets its neighbour.
    return Math.max(floor, Math.ceil(label) + 24 + (c.sortBy ? 16 : 0))
  }
  const widthOf = (c: Column<T>) => {
    const chosen = dragWidth?.key === c.key ? dragWidth.width : widths[c.key]
    const start = c === subject ? (c.width ?? SUBJECT_MIN) : (c.width ?? KIND_WIDTH[kindOf(c)])
    return Math.max(minOf(c), Math.round(chosen ?? start))
  }
  const tableMinWidth = shown.reduce((sum, c) => sum + widthOf(c), 0)

  const saveWidth = (key: string, width: number) => {
    if (customizable) onPrefsChange({ ...effective, widths: { ...(effective.widths ?? {}), [key]: Math.round(width) } })
    else setLocalWidths((current) => ({ ...current, [key]: Math.round(width) }))
  }

  const virtual = view.length > VIRTUALIZE_ABOVE
  useEffect(() => {
    const el = scroller.current
    if (!el) return
    const measure = () => {
      setViewport(el.clientHeight)
      setGridWidth(el.clientWidth)
    }
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    measure()
    return () => ro.disconnect()
  }, [])

  // Measure a real row. One is enough: they are uniform by construction.
  useEffect(() => {
    const tr = body.current?.querySelector('tr[data-row]')
    if (!tr) return
    const h = tr.getBoundingClientRect().height
    if (h > 0 && Math.abs(h - rowH) > 0.5) setRowH(h)
  }, [rowH, shown.length, narrow, density, view.length === 0])

  // Measure the header labels: a column is never narrower than its header.
  useLayoutEffect(() => {
    const next: Record<string, number> = {}
    let changed = false
    head.current?.querySelectorAll<HTMLElement>('[data-label]').forEach((el) => {
      const key = el.dataset.label!
      const width = el.getBoundingClientRect().width
      if (width <= 0) return
      next[key] = width
      if (Math.abs((labelWidths[key] ?? 0) - width) > 0.5) changed = true
    })
    if (changed) setLabelWidths((current) => ({ ...current, ...next }))
  })

  // Keep React's idea of the scroll position tied to the DOM's when the row set changes underneath it.
  useEffect(() => {
    const el = scroller.current
    if (el && el.scrollTop !== scrollTop) setScrollTop(el.scrollTop)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view.length, virtual])

  // The table is one tab stop: controls inside cells are reached with Left/Right from their row.
  const focusRow = (index: number): boolean => {
    const row = body.current?.querySelector<HTMLElement>(`tr[data-index="${index}"]`)
    if (!row) return false
    // The grid's own scroll is positioned by `moveTo` when windowed; this settles the PAGE, whose fold may cut
    // the grid's box (a tall grid on a short window), so the focused row is never off screen.
    row.focus({ preventScroll: true })
    row.scrollIntoView?.({ block: 'nearest' })
    return true
  }

  useLayoutEffect(() => {
    body.current?.querySelectorAll<HTMLElement>(CONTROLS).forEach((el) => {
      if (el.tabIndex !== -1) el.tabIndex = -1
    })
    const index = pendingFocus.current
    if (index != null && focusRow(index)) pendingFocus.current = null
  })

  const loadedAt = status?.loadedAt
  const staleAfter = status?.staleAfter
  useEffect(() => {
    if (loadedAt == null || staleAfter == null) return
    const timer = setInterval(() => setNow(Date.now()), 15_000)
    return () => clearInterval(timer)
  }, [loadedAt, staleAfter])

  const firstLoad = status?.loading === true && rows.length === 0
  useEffect(() => {
    if (!firstLoad) { setSlow(false); return }
    const timer = setTimeout(() => setSlow(true), 10_000)
    return () => clearTimeout(timer)
  }, [firstLoad])

  useEffect(() => () => { if (tipTimer.current) clearTimeout(tipTimer.current) }, [])

  const activeCursor = Math.min(cursor, Math.max(0, view.length - 1))
  let first = 0
  let last = view.length
  if (virtual) {
    first = Math.max(0, Math.floor(scrollTop / rowH) - OVERSCAN)
    last = Math.min(view.length, Math.ceil((scrollTop + viewport) / rowH) + OVERSCAN)
  }
  const slice = virtual ? view.slice(first, last) : view
  // The one row in the Tab order. A windowed grid may not draw the cursor's row
  // (a sort or refresh moved the open row away, or the list was scrolled):
  // then the first drawn row takes the stop, and focusing it moves the cursor.
  const tabStop = virtual && (activeCursor < first || activeCursor >= last)
    ? Math.min(last - 1, Math.max(first, Math.floor(scrollTop / rowH)))
    : activeCursor

  /** Scrolls a windowed grid so row `index` is drawn and inside the box. */
  const reveal = (index: number) => {
    const el = scroller.current
    if (!virtual || !el) return
    const top = index * rowH
    const headerH = narrow ? 0 : HEADER_HEIGHT
    if (top < el.scrollTop) el.scrollTop = top
    else if (top + rowH > el.scrollTop + el.clientHeight - headerH) el.scrollTop = top + rowH - el.clientHeight + headerH
  }

  const moveTo = (index: number) => {
    const next = Math.max(0, Math.min(view.length - 1, index))
    setCursor(next)
    reveal(next)
    // A row outside the drawn window is focused once the scroll has drawn it.
    pendingFocus.current = focusRow(next) ? null : next
    return next
  }

  // The row whose panel is open takes the cursor and is brought into view once
  // per subject, including one that arrives before its row has loaded. Focus
  // stays put, and a later refresh that reorders the rows does not scroll back.
  const revealed = useRef<string | null>(null)
  useEffect(() => {
    if (openKey === null) { revealed.current = null; return }
    if (openIndex < 0) return
    // Same subject at a new index (a sort, a refresh): the cursor follows it, without scrolling.
    if (revealed.current === openKey) { setCursor(openIndex); return }
    revealed.current = openKey
    setCursor(openIndex)
    reveal(openIndex)
    body.current?.querySelector<HTMLElement>(`tr[data-index="${openIndex}"]`)?.scrollIntoView?.({ block: 'nearest' })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [openKey, openIndex])

  const headerTargets = () => Array.from(head.current?.querySelectorAll<HTMLElement>('[data-th]') ?? [])

  const hideTip = () => {
    if (tipTimer.current) clearTimeout(tipTimer.current)
    tipTimer.current = null
    setTip(null)
  }
  // A value is cut short when its cell, or anything inside it, is wider than its box. MAC and IP never are.
  const clipped = (td: HTMLElement) => {
    if (td.dataset.kind === 'mac' || td.dataset.kind === 'ip') return false
    const inner = td.firstElementChild as HTMLElement | null
    if (!inner) return false
    return [inner, ...Array.from(inner.querySelectorAll<HTMLElement>('*'))].some((el) => el.scrollWidth > el.clientWidth + 1)
  }
  const headerOf = (key: string | undefined) => columns.find((c) => c.key === key)?.header ?? ''
  const showRowTip = (row: HTMLElement) => {
    const lines = Array.from(row.querySelectorAll<HTMLElement>('td')).filter(clipped)
      .map((td) => `${headerOf(td.dataset.col)}: ${td.textContent ?? ''}`)
    if (lines.length === 0) return
    const rect = row.getBoundingClientRect()
    setTip({ x: Math.max(8, rect.left + 12), y: rect.bottom + 4, lines })
  }

  const onBodyKeyDown = (event: ReactKeyboardEvent<HTMLTableSectionElement>) => {
    const target = event.target as HTMLElement
    const rowEl = target.closest<HTMLElement>('tr[data-row]')
    if (!rowEl) return
    const index = Number(rowEl.dataset.index)
    if (event.key === 'Escape') {
      hideTip()
      if (target !== rowEl) {
        event.preventDefault()
        event.stopPropagation()
        rowEl.focus()
      } else if (panel && panel.key !== null) {
        event.preventDefault()
        panel.onClose()
      }
      return
    }
    // A field or a select owns its arrow keys; Escape returns to the row.
    if (target !== rowEl && isEntryControl(target)) return
    const page = Math.max(1, Math.floor(viewport / rowH) - 1)
    const jump: Record<string, number> = {
      ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: view.length - 1,
      PageDown: index + page, PageUp: index - page,
    }
    if (event.key in jump) {
      event.preventDefault()
      if (event.key === 'ArrowUp' && index === 0 && !narrow) { headerTargets()[0]?.focus(); return }
      const next = moveTo(jump[event.key])
      if (panel && panel.key !== null && view[next] && rowKey(view[next]) !== panel.key) panel.onFollow(view[next])
      return
    }
    if (event.key === 'ArrowRight' || event.key === 'ArrowLeft') {
      const controls = Array.from(rowEl.querySelectorAll<HTMLElement>(CONTROLS)).filter((el) => !el.hasAttribute('disabled'))
      const at = controls.indexOf(target)
      const next = at + (event.key === 'ArrowRight' ? 1 : -1)
      event.preventDefault()
      if (next < 0) rowEl.focus()
      else controls[next]?.focus()
      return
    }
    if (target === rowEl && onRowClick && (event.key === 'Enter' || event.key === ' ')) {
      event.preventDefault()
      onRowClick(view[index])
    }
  }

  const onHeadKeyDown = (event: ReactKeyboardEvent<HTMLTableSectionElement>) => {
    const target = (event.target as HTMLElement).closest<HTMLElement>('[data-th]')
    if (!target) return
    const key = target.dataset.th!
    const column = shown.find((c) => c.key === key)
    if (event.altKey && (event.key === 'ArrowLeft' || event.key === 'ArrowRight') && column) {
      event.preventDefault()
      saveWidth(key, Math.max(minOf(column), widthOf(column) + (event.key === 'ArrowRight' ? RESIZE_STEP : -RESIZE_STEP)))
      return
    }
    const targets = headerTargets()
    const at = targets.indexOf(target)
    const to: Record<string, number> = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: targets.length - 1 }
    if (event.key in to) {
      event.preventDefault()
      targets[Math.max(0, Math.min(targets.length - 1, to[event.key]))]?.focus()
    } else if (event.key === 'ArrowDown' && view.length > 0) {
      event.preventDefault()
      moveTo(activeCursor)
    }
  }

  const startResize = (event: ReactPointerEvent<HTMLSpanElement>, column: Column<T>) => {
    event.preventDefault()
    event.stopPropagation()
    const handle = event.currentTarget
    const startX = event.clientX
    const th = handle.closest('th')
    const startWidth = th ? th.getBoundingClientRect().width : widthOf(column)
    const min = minOf(column)
    let width = startWidth
    handle.setPointerCapture?.(event.pointerId)
    const move = (e: PointerEvent) => {
      width = Math.max(min, startWidth + e.clientX - startX)
      setDragWidth({ key: column.key, width })
    }
    const up = () => {
      handle.removeEventListener('pointermove', move)
      handle.removeEventListener('pointerup', up)
      handle.removeEventListener('pointercancel', up)
      setDragWidth(null)
      if (Math.abs(width - startWidth) >= 1) saveWidth(column.key, width)
    }
    handle.addEventListener('pointermove', move)
    handle.addEventListener('pointerup', up)
    handle.addEventListener('pointercancel', up)
  }

  /** Double-click on a header edge: as wide as the widest value drawn. */
  const fit = (column: Column<T>) => {
    let widest = 0
    body.current?.querySelectorAll<HTMLElement>(`td[data-col="${CSS.escape(column.key)}"]`).forEach((td) => {
      const inner = td.firstElementChild as HTMLElement | null
      const content = inner ? inner.scrollWidth : 0
      widest = Math.max(widest, content + 24)
    })
    saveWidth(column.key, Math.max(minOf(column), Math.ceil(widest)))
  }

  const cycleSort = (key: string) => setSort((s) =>
    s?.key !== key ? { key, dir: 1 } : s.dir === 1 ? { key, dir: -1 } : null)

  const filtered = (filters?.fields.some((f) => f.selected !== '') ?? false) || (search?.value ?? '') !== ''
  const toolbarEl = useRef<HTMLDivElement>(null)
  const clearFilters = () => {
    filters?.fields.forEach((f) => { if (f.selected !== '') f.onChange('') })
    if (search && search.value !== '') search.onChange('')
    // The button that was pressed leaves the page with the empty state: hand focus to a control that stays,
    // as removing a chip does ("Add filter"), or to the search field when the grid has no filters.
    const stays = toolbarEl.current?.querySelector<HTMLElement>('[data-add-filter]') ?? toolbarEl.current?.querySelector<HTMLElement>('input.dg-search')
    stays?.focus()
  }
  const failed = status?.error !== undefined && status.error !== ''
  const staleFor = loadedAt != null && staleAfter != null ? Math.floor(now / 1000) - loadedAt : 0
  const stale = !failed && rows.length > 0 && staleAfter != null && staleFor > staleAfter

  const retry = status?.onRetry && (
    <button type="button" className="dg-text-button" onClick={status.onRetry}>Retry</button>
  )
  const toolbarLeft = failed && rows.length > 0 ? (
    <div className="dg-refresh-error" role="alert">
      <span className="dg-dot" data-tone="warning" aria-hidden="true" />
      <span>Couldn’t refresh.{loadedAt != null ? ` Showing data from ${timeOfDay(loadedAt, now)}.` : ' Showing the data loaded earlier.'}</span>
      {retry}
      <span className="dg-reason" title={status?.error}>{status?.error}</span>
    </div>
  ) : (
    <>
      {count != null && <span className="dg-count">{count}</span>}
      {stale && loadedAt != null && (
        <span className="dg-stale">
          <span className="dg-dot" data-tone="warning" aria-hidden="true" />
          Updated {age(loadedAt, now)}
        </span>
      )}
    </>
  )
  const hasToolbar = count != null || filters !== undefined || search !== undefined || customizable ||
    exportAction != null || action != null || (failed && rows.length > 0)

  const header = (
    <thead ref={head} role={narrow ? 'rowgroup' : undefined} onKeyDown={onHeadKeyDown}>
      <tr role={narrow ? 'row' : undefined} aria-rowindex={totalRows == null ? undefined : 1}>
        {shown.map((c, i) => {
          const canSort = sortable(c)
          const sorted = canSort && sort?.key === c.key ? sort.dir : 0
          const tabIndex = view.length === 0 && i === 0 ? 0 : -1
          const label = <span className="dg-th-label" data-label={c.key}>{c.header}</span>
          return (
            <th
              key={c.key}
              scope="col"
              role={narrow ? 'columnheader' : undefined}
              data-kind={kindOf(c)}
              data-slot={narrow ? slotOf(c) : undefined}
              data-pinned={c === subject || undefined}
              aria-sort={!canSort ? undefined : sorted === 0 ? 'none' : sorted === 1 ? 'ascending' : 'descending'}
            >
              {canSort ? (
                <button type="button" className="dg-th-target" data-th={c.key} tabIndex={tabIndex} onClick={() => cycleSort(c.key)}>
                  {label}
                  {sorted !== 0 && (
                    <svg className="dg-sort-arrow" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
                      <path d={sorted === 1 ? 'M6 10V2M2.5 5.5L6 2l3.5 3.5' : 'M6 2v8M2.5 6.5L6 10l3.5-3.5'} />
                    </svg>
                  )}
                </button>
              ) : (
                <span className="dg-th-target" data-th={c.key} tabIndex={tabIndex}>{label}</span>
              )}
              {!narrow && (
                <span
                  className="dg-resize"
                  aria-hidden="true"
                  onPointerDown={(event) => startResize(event, c)}
                  onDoubleClick={() => fit(c)}
                  onClick={(event) => event.stopPropagation()}
                />
              )}
            </th>
          )
        })}
      </tr>
    </thead>
  )

  const bodyEl = (
    <tbody
      ref={body}
      role={narrow ? 'rowgroup' : undefined}
      onKeyDown={onBodyKeyDown}
      onFocus={(event) => {
        const rowEl = (event.target as HTMLElement).closest<HTMLElement>('tr[data-row]')
        if (!rowEl) return
        const index = Number(rowEl.dataset.index)
        if (index !== cursor) setCursor(index)
        let keyboard = false
        try { keyboard = event.target === rowEl && rowEl.matches(':focus-visible') } catch { keyboard = false }
        if (keyboard) showRowTip(rowEl)
      }}
      onBlur={hideTip}
      onMouseOver={(event) => {
        const td = (event.target as HTMLElement).closest<HTMLElement>('td[data-col]')
        if (tipTimer.current) clearTimeout(tipTimer.current)
        if (!td || !clipped(td)) { setTip(null); return }
        tipTimer.current = setTimeout(() => {
          const rect = td.getBoundingClientRect()
          setTip({ x: Math.max(8, rect.left + 12), y: rect.bottom + 4, lines: [td.textContent ?? ''] })
        }, 400)
      }}
      onMouseLeave={hideTip}
    >
      {/* Spacers carry the height of the rows that are not rendered, so the scrollbar reflects the whole grid. */}
      {virtual && first > 0 && (
        <tr className="dg-spacer" style={{ height: first * rowH }} aria-hidden>
          <td colSpan={shown.length} />
        </tr>
      )}
      {slice.map((row, i) => {
        const index = first + i
        return (
          <tr
            key={rowKey(row)}
            data-row
            role={narrow ? 'row' : undefined}
            data-index={index}
            data-clickable={onRowClick ? true : undefined}
            aria-current={openKey !== null && index === openIndex ? 'true' : undefined}
            tabIndex={index === tabStop ? 0 : -1}
            aria-rowindex={totalRows == null ? undefined : Math.max(0, rowOffset) + index + 2}
            onClick={(event) => {
              if (onRowClick && !isInteractiveDescendant(event.target, event.currentTarget)) onRowClick(row)
            }}
          >
            {shown.map((c) => (
              <td key={c.key} role={narrow ? 'cell' : undefined} data-col={c.key} data-kind={kindOf(c)} data-slot={narrow ? slotOf(c) : undefined} data-pinned={c === subject || undefined}>
                <span className="dg-cell">{c.render(row)}</span>
              </td>
            ))}
          </tr>
        )
      })}
      {virtual && last < view.length && (
        <tr className="dg-spacer" style={{ height: (view.length - last) * rowH }} aria-hidden>
          <td colSpan={shown.length} />
        </tr>
      )}
    </tbody>
  )

  const below = rows.length > 0 ? null : firstLoad ? (
    <div className="dg-skeleton">
      <span className="dg-sr-only" role="status">{slow ? `Still loading ${noun}…` : `Loading ${noun}…`}</span>
      <div className="dg-skeleton-rows" aria-hidden="true">
        {Array.from({ length: 8 }, (_, r) => (
          <div key={r} className="dg-skeleton-row">
            {(narrow ? shown.slice(0, 1) : shown).map((c, i) => (
              <span key={c.key} style={narrow || i === 0 ? { flex: '1 1 0', minWidth: SUBJECT_MIN } : { flex: `0 0 ${widthOf(c)}px` }}>
                <i style={{ width: `${40 + ((r * 7 + i * 13) % 5) * 10}%` }} />
              </span>
            ))}
          </div>
        ))}
      </div>
      {slow && <p className="dg-still" aria-hidden="true">Still loading…</p>}
    </div>
  ) : failed ? (
    <div className="dg-state" role="alert">
      <p><span className="dg-dot" data-tone="critical" aria-hidden="true" />Couldn’t load {noun}.</p>
      <p className="dg-state-reason">{status?.error}</p>
      {retry}
    </div>
  ) : filtered ? (
    <div className="dg-state">
      <p>No {noun} match these filters.</p>
      <button type="button" className="dg-text-button" onClick={clearFilters}>Clear filters</button>
    </div>
  ) : (
    <div className="dg-state">
      <p>{empty}</p>
      {emptyAction}
    </div>
  )

  const from = paging ? (paging.total === 0 ? 0 : paging.offset + 1) : 0
  const to = paging ? Math.min(paging.offset + rows.length, paging.total) : 0

  return (
    <div className="dg" data-mode={narrow ? 'list' : 'table'} data-virtual={virtual || undefined}>
      {hasToolbar && (
        <div ref={toolbarEl} className="dg-toolbar">
          <div className="dg-toolbar-left">
            {toolbarLeft}
            {filters && <FilterChips filters={filters} narrow={narrow} />}
          </div>
          <div className="dg-toolbar-right">
            {search && (
              <input
                id={searchID}
                type="search"
                className="dg-search"
                aria-label={search.label ?? 'Filter this list'}
                placeholder={search.label ?? 'Filter this list'}
                value={search.value}
                onChange={(event) => search.onChange(event.target.value)}
              />
            )}
            {customizable && !narrow && (
              <ColumnPicker
                columns={ordered.map((c) => ({
                  key: c.key,
                  header: c.header,
                  locked: c === subject || c.required === true,
                  visible: c === subject || columnVisible(c, effective),
                  movable: c !== subject,
                }))}
                onToggle={(key, on) => onPrefsChange(toggleColumn(effective, key, on))}
                onMove={(key, delta) => {
                  const keys = ordered.slice(1).map((c) => c.key)
                  const target = keys[keys.indexOf(key) + delta]
                  // The FULL key list, hidden columns included, so a column shown later comes back where it was put.
                  if (target) onPrefsChange({ ...effective, order: moveColumn(keys, key, target) })
                }}
                onDrop={(fromKey, toKey) => onPrefsChange({
                  ...effective, order: moveColumn(ordered.slice(1).map((c) => c.key), fromKey, toKey),
                })}
                onReset={() => onPrefsChange({ hidden: [], order: [] })}
              />
            )}
            {exportAction}
            {action}
          </div>
        </div>
      )}
      <div
        ref={scroller}
        className="dg-scroll"
        data-scrolled-x={scrolledX || undefined}
        onScroll={(event) => {
          setScrollTop(event.currentTarget.scrollTop)
          setScrolledX(event.currentTarget.scrollLeft > 0)
          if (tip) hideTip()
        }}
      >
        <table
          className="dg-table"
          role={narrow ? 'table' : undefined}
          aria-label={tableLabel}
          aria-rowcount={totalRows == null ? undefined : totalRows + 1}
          style={narrow ? undefined : { minWidth: tableMinWidth }}
        >
          {!narrow && (
            <colgroup>
              {shown.map((c) => <col key={c.key} style={c === subject ? undefined : { width: widthOf(c) }} />)}
            </colgroup>
          )}
          {header}
          {bodyEl}
        </table>
        {below}
      </div>
      {virtual && (
        <p className="dg-note">Rows are drawn as you scroll, so the browser’s find-in-page searches only the rows on screen.</p>
      )}
      {paging && (
        <div className="dg-footer">
          <span className="dg-range">{paging.total === 0 ? '0 of 0' : range(from, to, paging.total)}</span>
          <div className="dg-footer-controls">
            <label>
              Rows per page
              <select value={paging.limit} onChange={(event) => paging.onLimit(Number(event.target.value))}>
                {(PAGE_SIZES.includes(paging.limit) ? PAGE_SIZES : [...PAGE_SIZES, paging.limit].sort((a, b) => a - b))
                  .map((n) => <option key={n} value={n}>{n}</option>)}
              </select>
            </label>
            <button type="button" className="ui-button" disabled={!paging.onPrevious} onClick={paging.onPrevious}>Previous</button>
            <button type="button" className="ui-button" disabled={!paging.onNext} onClick={paging.onNext}>Next</button>
          </div>
        </div>
      )}
      {tip && (
        <div className="dg-tip" aria-hidden="true" style={{ left: tip.x, top: tip.y }}>
          {tip.lines.map((line, i) => <div key={i}>{line}</div>)}
        </div>
      )}
    </div>
  )
}
