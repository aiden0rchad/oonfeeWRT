import { afterEach, describe, expect, it, vi } from 'vitest'
import { useState } from 'react'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { DataGrid } from './DataGrid'
import type { Column } from './DataGrid'
import { useColumnPrefs, useUrlFilters } from './gridHooks'
import type { GridFilters } from './gridParts'
import type { ColumnPrefs } from '../lib/columns'
import { DetailsPopover, Unknown } from './ui'

/**
 * Component tests for the shared table.
 *
 * happy-dom has no layout engine: getBoundingClientRect returns zeros and
 * clientHeight is 0. Row height, the sticky header, header widths, the pinned
 * column and the 720 px list rows are therefore proved in the browser tests
 * (e2e/desktop.spec.ts), not here.
 */

interface Row {
  id: string
  name: string
  count: number | null
}

const rows: Row[] = [
  { id: 'a', name: 'alpha', count: 3 },
  { id: 'b', name: 'beta', count: null },
  { id: 'c', name: 'gamma', count: 0 },
]

const columns: Column<Row>[] = [
  { key: 'name', header: 'Name', render: (r) => r.name },
  { key: 'id', header: 'ID', render: (r) => r.id, sortBy: (r) => r.id },
  {
    key: 'count',
    header: 'Count',
    kind: 'number',
    render: (r) => (r.count == null ? <Unknown why="never measured" /> : r.count),
    sortBy: (r) => r.count ?? -1,
  },
]

const noPrefs: ColumnPrefs = { hidden: [], order: [] }
const base = { rows, columns, rowKey: (r: Row) => r.id, noun: 'things' }

function headers(): string[] {
  return screen.getAllByRole('columnheader').map((th) => th.textContent?.trim() ?? '')
}

function bodyRows(): HTMLElement[] {
  return screen.getAllByRole('row').filter((r) => r.hasAttribute('data-row'))
}

/** The first cell of every drawn row: the row's identity, in drawn order. */
function rowNames(): string[] {
  return bodyRows().map((r) => within(r).getAllByRole('cell')[0].textContent ?? '')
}

afterEach(() => window.history.replaceState(null, '', '/'))

// A popover in a cell (its trigger, and its panel, which is inside the cell in the document) is a control beside the
// value: a cut-short value's tip prints the value alone, the same with the panel open or closed, and pointing at the
// panel shows no tip over it.
describe('DataGrid truncation tip with a popover in the cell', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  it('prints the value without the trigger or panel, and shows nothing for the panel itself', () => {
    vi.useFakeTimers()
    // The name is cut short: wider than its box. Nothing else is.
    vi.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(function (this: HTMLElement) {
      return this.classList.contains('cut-name') ? 200 : 0
    })
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(function (this: HTMLElement) {
      return this.classList.contains('cut-name') ? 80 : 0
    })
    const withReadings: Column<Row>[] = [{
      key: 'name', header: 'Name',
      render: (r) => <span><span className="cut-name">{r.name} access point</span><span> · radio0</span>
        <DetailsPopover triggerLabel="Readings" title={`Readings · ${r.name}`}>Signal −49 dBm</DetailsPopover></span>,
    }]
    const { container } = render(<DataGrid {...base} rows={rows.slice(0, 1)} columns={withReadings} />)
    const tipOver = (el: Element) => {
      fireEvent.mouseOver(el)
      act(() => { vi.advanceTimersByTime(500) })
      return container.querySelector('.dg-tip')?.textContent ?? null
    }
    expect(tipOver(container.querySelector('.cut-name')!)).toBe('alpha access point · radio0')
    fireEvent.click(screen.getByRole('button', { name: 'Readings' }), { detail: 1 })
    expect(tipOver(container.querySelector('.cut-name')!)).toBe('alpha access point · radio0')
    expect(tipOver(screen.getByText('Signal −49 dBm'))).toBeNull()
  })

  it('shows no tip for a cell whose only cut-short content is its popover', () => {
    vi.useFakeTimers()
    // The popover's trigger label is the one thing wider than its box.
    vi.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(function (this: HTMLElement) {
      return this.classList.contains('details-popover-trigger') ? 200 : 0
    })
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(function (this: HTMLElement) {
      return this.classList.contains('details-popover-trigger') ? 80 : 0
    })
    const onlyReadings: Column<Row>[] = [
      { key: 'name', header: 'Name', render: (r) => <span>{r.name}</span> },
      { key: 'readings', header: 'Readings', render: (r) => <span><DetailsPopover triggerLabel="Readings" title={`Readings · ${r.name}`}>Signal −49 dBm</DetailsPopover></span> },
    ]
    const { container } = render(<DataGrid {...base} rows={rows.slice(0, 1)} columns={onlyReadings} />)
    fireEvent.mouseOver(screen.getByRole('button', { name: 'Readings' }))
    act(() => { vi.advanceTimersByTime(500) })
    expect(container.querySelector('.dg-tip')).toBeNull()
  })

  // The value beside the popover shows whole; only the trigger's label is cut, which makes the box holding both wider
  // than it is. That is not a cut value, so no tip repeats the value that is already in view, by pointer or by a row
  // focused from the keyboard.
  it('shows no tip when only the trigger beside a whole value is cut', () => {
    vi.useFakeTimers()
    const wide = (el: HTMLElement) => el.classList.contains('details-popover-trigger') || el.classList.contains('band-and-details')
    vi.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockImplementation(function (this: HTMLElement) { return wide(this) ? 200 : 0 })
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(function (this: HTMLElement) { return wide(this) ? 80 : 0 })
    const matches = Element.prototype.matches
    vi.spyOn(Element.prototype, 'matches').mockImplementation(function (this: Element, selector: string) {
      return selector === ':focus-visible' ? this === document.activeElement : matches.call(this, selector)
    })
    const mixed: Column<Row>[] = [{
      key: 'band', header: 'Band',
      render: (r) => <span className="band-and-details">5 GHz<DetailsPopover triggerLabel="Details" title={`Details · ${r.name}`}>Signal −49 dBm</DetailsPopover></span>,
    }]
    const { container } = render(<DataGrid {...base} rows={rows.slice(0, 1)} columns={mixed} />)
    fireEvent.mouseOver(screen.getByText('5 GHz'))
    act(() => { vi.advanceTimersByTime(500) })
    expect(container.querySelector('.dg-tip')).toBeNull()
    act(() => { container.querySelector<HTMLElement>('tbody tr[data-row]')!.focus() })
    act(() => { vi.advanceTimersByTime(500) })
    expect(container.querySelector('.dg-tip')).toBeNull()
  })

  // The value itself runs past the cell, though its wrapper (wider than the cell) holds it whole: it is cut, and its
  // tip shows, by pointer and by a row focused from the keyboard.
  it('shows the tip when the value beside a popover runs past the cell', () => {
    vi.useFakeTimers()
    const matches = Element.prototype.matches
    vi.spyOn(Element.prototype, 'matches').mockImplementation(function (this: Element, selector: string) {
      return selector === ':focus-visible' ? this === document.activeElement : matches.call(this, selector)
    })
    const rect = (left: number, right: number) => ({ left, right, width: right - left, top: 0, bottom: 20, height: 20, x: left, y: 0, toJSON: () => ({}) }) as DOMRect
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
      return this.classList.contains('band-and-details') ? rect(0, 400) : rect(0, 100)
    })
    const range = Range.prototype as Range & { getBoundingClientRect?: () => DOMRect }
    const had = Object.prototype.hasOwnProperty.call(range, 'getBoundingClientRect')
    const original = range.getBoundingClientRect
    range.getBoundingClientRect = () => rect(0, 300)
    try {
      const mixed: Column<Row>[] = [{
        key: 'band', header: 'Band',
        render: (r) => <span className="band-and-details">5 GHz<DetailsPopover triggerLabel="Details" title={`Details · ${r.name}`}>Signal −49 dBm</DetailsPopover></span>,
      }]
      const { container } = render(<DataGrid {...base} rows={rows.slice(0, 1)} columns={mixed} />)
      fireEvent.mouseOver(screen.getByText('5 GHz'))
      act(() => { vi.advanceTimersByTime(500) })
      expect(container.querySelector('.dg-tip')?.textContent).toBe('5 GHz')
      fireEvent.mouseLeave(container.querySelector('tbody')!)
      act(() => { container.querySelector<HTMLElement>('tbody tr[data-row]')!.focus() })
      expect(container.querySelector('.dg-tip')?.textContent).toBe('Band: 5 GHz')
    } finally {
      if (had) range.getBoundingClientRect = original
      else delete (range as { getBoundingClientRect?: unknown }).getBoundingClientRect
    }
  })
})

describe('DataGrid', () => {
  it('renders every row while the grid is small', () => {
    render(<DataGrid {...base} />)
    expect(bodyRows()).toHaveLength(3)
  })

  // A grid of 13,000 clients must not put 13,000 rows in the DOM. There is no
  // layout here, so the window resolves to its overscan: what is asserted is
  // that windowing ENGAGED, not the exact count.
  it('windows a large grid instead of rendering all of it', () => {
    const many = Array.from({ length: 400 }, (_, i) => ({ id: `r${i}`, name: `row ${i}`, count: i }))
    render(<DataGrid {...base} rows={many} />)
    const drawn = bodyRows().length
    expect(drawn).toBeGreaterThan(0)
    expect(drawn).toBeLessThan(many.length)
  })

  it('keeps one drawn row in the Tab order when a sort moves the open row out of the drawn window', () => {
    const many = Array.from({ length: 200 }, (_, i) => ({ id: `r${String(i).padStart(3, '0')}`, name: `row ${i}`, count: i }))
    const panel = { key: 'r000', docked: true, onFollow: () => {}, onClose: () => {}, onOrder: () => {} }
    render(<DataGrid {...base} rows={many} panel={panel} />)
    const stops = () => bodyRows().filter((row) => row.tabIndex === 0)
    expect(stops()).toHaveLength(1)
    // Sorting by ID twice puts the open row last, far outside what is drawn.
    fireEvent.click(screen.getByRole('button', { name: /^ID/ }))
    fireEvent.click(screen.getByRole('button', { name: /^ID/ }))
    expect(bodyRows().some((row) => row.getAttribute('aria-current') === 'true')).toBe(false)
    expect(stops()).toHaveLength(1)
  })

  it('hides a column the preferences hide, and never the subject column', () => {
    render(<DataGrid {...base} prefs={{ hidden: ['id', 'name'], order: [] }} onPrefsChange={() => {}} />)
    // A grid of attributes belonging to nothing is worse than one with an unwanted column.
    expect(headers()).toEqual(['Name', 'Count'])
  })

  it('applies a saved column order behind the subject column, which stays first', () => {
    render(<DataGrid {...base} prefs={{ hidden: [], order: ['count', 'name', 'id'] }} onPrefsChange={() => {}} />)
    expect(headers()).toEqual(['Name', 'Count', 'ID'])
  })

  it('keeps a column that is hidden by default out of the table until it is turned on', () => {
    const withExtra: Column<Row>[] = [...columns, { key: 'extra', header: 'Extra', defaultHidden: true, render: () => 'x' }]
    render(<Grid cols={withExtra} />)
    expect(headers()).toEqual(['Name', 'ID', 'Count'])
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    const box = screen.getByRole('checkbox', { name: 'Extra' }) as HTMLInputElement
    expect(box.checked).toBe(false)
    fireEvent.click(box)
    expect(headers()).toEqual(['Name', 'ID', 'Count', 'Extra'])
  })

  // The reorder controls act on the FULL key list, hidden columns included.
  // Rewriting only the visible ones loses the hidden ones' places, so showing a
  // column later drops it somewhere the operator never chose.
  it('reorders through the picker and keeps a hidden column where it was put', () => {
    const four: Column<Row>[] = [...columns, { key: 'extra', header: 'Extra', render: () => 'x' }]
    const view = render(<Grid cols={four} />)
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'Count', 'Extra'])

    // Moving a visible column steps over the hidden one's place, not around it.
    fireEvent.click(screen.getByLabelText('Move Extra up'))
    expect(headers()).toEqual(['Name', 'Extra', 'Count'])
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'ID', 'Extra', 'Count'])

    // A hidden column can itself be moved.
    fireEvent.click(screen.getByLabelText('ID'))
    fireEvent.click(screen.getByLabelText('Move ID down'))
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'Extra', 'ID', 'Count'])

    view.unmount()
    render(<Grid cols={four} />)
    expect(headers()).toEqual(['Name', 'Extra', 'ID', 'Count'])
  })

  it('reorders by dragging a handle in the picker, and resets to the default', () => {
    render(<Grid />)
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    const items = () => within(screen.getByRole('dialog', { name: 'Columns' })).getAllByRole('listitem')
    const pickerOrder = () => items().map((li) => within(li).getByRole('checkbox').closest('label')?.textContent)
    // The handle is the only thing a pointer can grab; drag one onto another's row.
    const drag = (from: number, onto: number) => {
      fireEvent.dragStart(within(items()[from]).getByText('⠿'), { dataTransfer: { effectAllowed: '', setData: vi.fn() } })
      fireEvent.drop(items()[onto])
    }
    expect(pickerOrder()).toEqual(['Name', 'ID', 'Count'])

    fireEvent.click(screen.getByLabelText('ID'))
    drag(2, 1)
    expect(pickerOrder()).toEqual(['Name', 'Count', 'ID'])
    expect(headers()).toEqual(['Name', 'Count'])
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'Count', 'ID'])

    // The subject column cannot be moved, and nothing can be dropped in front of it.
    drag(2, 0)
    expect(pickerOrder()).toEqual(['Name', 'Count', 'ID'])
    expect(headers()).toEqual(['Name', 'Count', 'ID'])

    fireEvent.click(screen.getByLabelText('Count'))
    expect(headers()).toEqual(['Name', 'ID'])
    fireEvent.click(screen.getByRole('button', { name: 'Reset to default' }))
    expect(headers()).toEqual(['Name', 'ID', 'Count'])
    expect(pickerOrder()).toEqual(['Name', 'ID', 'Count'])
  })

  it('sorts through a native button: ascending, descending, then unsorted', () => {
    render(<DataGrid {...base} />)
    const header = (i: number) => screen.getAllByRole('columnheader')[i]
    const button = (i: number) => within(header(i)).getByRole('button')
    expect(header(1).getAttribute('aria-sort')).toBe('none')
    expect(header(0).getAttribute('aria-sort')).toBeNull()
    fireEvent.click(button(1))
    expect(rowNames()).toEqual(['alpha', 'beta', 'gamma'])
    expect(header(1).getAttribute('aria-sort')).toBe('ascending')
    fireEvent.click(button(1))
    expect(rowNames()).toEqual(['gamma', 'beta', 'alpha'])
    expect(header(1).getAttribute('aria-sort')).toBe('descending')
    fireEvent.click(button(1))
    expect(header(1).getAttribute('aria-sort')).toBe('none')
    expect(rowNames()).toEqual(['alpha', 'beta', 'gamma'])

    // Another column takes over the sort; an unknown count sorts below every measured one.
    fireEvent.click(button(2))
    expect(header(2).getAttribute('aria-sort')).toBe('ascending')
    expect(header(1).getAttribute('aria-sort')).toBe('none')
    expect(rowNames()).toEqual(['beta', 'gamma', 'alpha'])
  })

  // Sorting one page orders the page, not the set: with no server sort the
  // header of a paged table is not a button at all.
  it('does not offer sorting while it holds one page of a larger set', () => {
    render(<DataGrid {...base} totalRows={1000} />)
    for (const th of screen.getAllByRole('columnheader')) {
      expect(th.getAttribute('aria-sort')).toBeNull()
      expect(within(th).queryByRole('button')).toBeNull()
    }
  })

  it('opens the pressed row from Enter or Space, and leaves child controls to themselves', () => {
    function Host() {
      const [opened, setOpened] = useState('nothing')
      const [acted, setActed] = useState('nothing')
      const interactive: Column<Row>[] = [
        columns[0],
        { key: 'action', header: 'Action', render: (r) => <button onClick={() => setActed(r.name)}>Act on {r.name}</button> },
      ]
      return (
        <>
          <DataGrid {...base} columns={interactive} onRowClick={(r) => setOpened(r.name)} />
          <p>Opened: {opened}</p>
          <p>Acted on: {acted}</p>
        </>
      )
    }
    render(<Host />)
    expect(screen.getByText('Opened: nothing')).toBeTruthy()

    bodyRows()[1].focus()
    expect(document.activeElement).toBe(bodyRows()[1])
    fireEvent.keyDown(bodyRows()[1], { key: 'Enter' })
    expect(screen.getByText('Opened: beta')).toBeTruthy()
    bodyRows()[0].focus()
    fireEvent.keyDown(bodyRows()[0], { key: ' ' })
    expect(screen.getByText('Opened: alpha')).toBeTruthy()

    const button = within(bodyRows()[1]).getByRole('button', { name: 'Act on beta' })
    fireEvent.click(button)
    fireEvent.keyDown(button, { key: 'Enter' })
    expect(screen.getByText('Acted on: beta')).toBeTruthy()
    expect(screen.getByText('Opened: alpha')).toBeTruthy()
  })

  it('is one tab stop: arrows move the row cursor and reach the controls inside a row', () => {
    const interactive: Column<Row>[] = [
      ...columns,
      { key: 'action', header: 'Action', render: (r) => <button>Act on {r.name}</button> },
    ]
    render(<DataGrid {...base} columns={interactive} onRowClick={() => {}} />)
    const stops = () => Array.from(document.querySelectorAll<HTMLElement>('.dg-table [tabindex="0"], .dg-table button:not([tabindex="-1"])'))
    expect(stops()).toEqual([bodyRows()[0]])

    bodyRows()[0].focus()
    fireEvent.keyDown(document.activeElement!, { key: 'ArrowDown' })
    expect(document.activeElement).toBe(bodyRows()[1])
    expect(stops()).toEqual([bodyRows()[1]])
    fireEvent.keyDown(document.activeElement!, { key: 'End' })
    expect(document.activeElement).toBe(bodyRows()[2])
    fireEvent.keyDown(document.activeElement!, { key: 'Home' })
    expect(document.activeElement).toBe(bodyRows()[0])

    // Right reaches the controls of the row in order; Left comes back to the row.
    fireEvent.keyDown(document.activeElement!, { key: 'ArrowRight' })
    expect(document.activeElement).toBe(within(bodyRows()[0]).getByRole('button', { name: 'Act on alpha' }))
    fireEvent.keyDown(document.activeElement!, { key: 'ArrowLeft' })
    expect(document.activeElement).toBe(bodyRows()[0])

    // Up from the first row reaches the header; Right walks it; Down returns.
    fireEvent.keyDown(document.activeElement!, { key: 'ArrowUp' })
    expect(document.activeElement?.textContent).toBe('Name')
    fireEvent.keyDown(document.activeElement!, { key: 'ArrowRight' })
    expect(document.activeElement).toBe(within(screen.getAllByRole('columnheader')[1]).getByRole('button'))
    fireEvent.keyDown(document.activeElement!, { key: 'ArrowDown' })
    expect(document.activeElement).toBe(bodyRows()[0])
  })

  it('names the table and exposes total row positions', () => {
    render(<DataGrid {...base} tableLabel="Inventory devices" totalRows={1000} rowOffset={40} />)
    const table = screen.getByRole('table', { name: 'Inventory devices' })
    expect(table.getAttribute('aria-rowcount')).toBe('1001')
    expect(bodyRows().map((row) => row.getAttribute('aria-rowindex'))).toEqual(['42', '43', '44'])
  })

  // An unknown value and a zero are different claims, and a grid that renders
  // both as blank-ish makes the difference unrecoverable.
  it('distinguishes an unknown value from a zero', () => {
    render(<DataGrid {...base} />)
    const [, beta, gamma] = bodyRows()
    expect(within(beta).getByRole('button', { name: 'Unknown: never measured' })).toBeTruthy()
    expect(gamma.textContent).toContain('0')
    expect(within(gamma).queryByRole('button', { name: /Unknown/ })).toBeNull()
  })

  // The list's state word and facts may be cells that no column stands behind.
  it('draws list-only cells in list rows and offers them nowhere else', () => {
    const list = { state: { header: 'State', render: (r: Row) => `state of ${r.name}` }, facts: ['id', { header: 'Extra', render: (r: Row) => `extra ${r.name}` }] }
    const view = render(<DataGrid {...base} list={list} prefs={noPrefs} onPrefsChange={() => {}} />)
    expect(screen.queryByText('state of alpha')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    expect(screen.queryByRole('checkbox', { name: /State|Extra/ })).toBeNull()
    view.unmount()
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: true, media: query, addEventListener: () => {}, removeEventListener: () => {} }))
    try {
      render(<DataGrid {...base} list={list} prefs={noPrefs} onPrefsChange={() => {}} />)
      const [first] = bodyRows()
      const row = within(first)
      // Identity, state word and facts are all in the row, in reading order.
      const parts = [row.getByText('alpha'), row.getByText('state of alpha'), row.getByText('a'), row.getByText('extra alpha')]
      parts.slice(1).forEach((part, i) => {
        expect(parts[i].compareDocumentPosition(part) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      })
    } finally {
      vi.unstubAllGlobals()
    }
  })

  // A windowed grid of wrapping rows draws every row it has no height for and measures it. A row that measures
  // nothing (not laid out yet: a hidden tab, a panel still opening) must neither be taken as a height nor make
  // the grid render again for nothing; the first commit after layout arrives measures it.
  it('waits for a wrapping row that measures zero height and measures it once layout arrives', () => {
    const many = Array.from({ length: 200 }, (_, i) => ({ id: `r${i}`, name: `row ${i}`, count: i }))
    let rowHeight = 0
    let renders = 0
    const counted: Column<Row>[] = [
      { key: 'name', header: 'Name', render: (r) => { if (r.id === 'r0') renders++; return r.name } },
      ...columns.slice(1),
    ]
    const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1200)
    const height = vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(400)
    const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const h = this.matches('tr[data-row]') ? rowHeight : 0
      return { x: 0, y: 0, top: 0, left: 0, right: 0, width: 0, bottom: h, height: h, toJSON: () => ({}) } as DOMRect
    })
    try {
      const wrap = () => 'one line'
      // A new element each time: rerendering the same one lets React skip the render.
      const grid = () => <DataGrid {...base} columns={counted} rows={many} rowsWrap={wrap} />
      const view = render(grid())
      // Nothing measured: every row is drawn, unwindowed, and the grid has settled rather than looped.
      expect(bodyRows()).toHaveLength(many.length)
      const settled = renders
      expect(settled).toBeLessThan(8)
      view.rerender(grid())
      expect(renders).toBe(settled + 1)
      expect(bodyRows()).toHaveLength(many.length)

      // Layout arrives: the next commit measures every row at 50 px and the window rests on those heights.
      rowHeight = 50
      view.rerender(grid())
      const drawn = bodyRows().length
      expect(drawn).toBeLessThan(many.length)
      const spacer = view.container.querySelector<HTMLElement>('tr.dg-spacer')
      expect(spacer?.style.height).toBe(`${(many.length - drawn) * 50}px`)
    } finally {
      width.mockRestore()
      height.mockRestore()
      rect.mockRestore()
    }
  })
})

describe('DataGrid states', () => {
  it('keeps the header and says what is absent, with at most one action', () => {
    render(<DataGrid {...base} rows={[]} empty="Nothing here yet." emptyAction={<button>Add one</button>} />)
    expect(screen.getByText('Nothing here yet.')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Add one' })).toBeTruthy()
    expect(headers()).toEqual(['Name', 'ID', 'Count'])
  })

  it('announces a first load without a spinner and keeps the header', () => {
    render(<DataGrid {...base} rows={[]} status={{ loading: true }} empty="Nothing here yet." />)
    expect(screen.getByRole('status').textContent).toBe('Loading things…')
    expect(screen.queryByText('Nothing here yet.')).toBeNull()
    expect(headers()).toEqual(['Name', 'ID', 'Count'])
  })

  it('says a load failed, with the reason and a way forward, instead of an empty result', () => {
    function Loading() {
      const [loaded, setLoaded] = useState(false)
      return <DataGrid {...base} rows={loaded ? rows : []} empty="Nothing here yet."
        status={loaded ? undefined : { error: 'store unavailable', onRetry: () => setLoaded(true) }} />
    }
    render(<Loading />)
    const alert = screen.getByRole('alert')
    expect(alert.textContent).toContain('Couldn’t load things.')
    expect(alert.textContent).toContain('store unavailable')
    expect(screen.queryByText('Nothing here yet.')).toBeNull()
    fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(rowNames()).toEqual(['alpha', 'beta', 'gamma'])
  })

  it('keeps earlier rows when a refresh fails and replaces the count with the failure', () => {
    const loadedAt = Math.floor(Date.now() / 1000)
    function Refreshing() {
      const [failed, setFailed] = useState(true)
      return <DataGrid {...base} count="3 things" status={failed ? { error: 'network down', onRetry: () => setFailed(false), loadedAt } : undefined} />
    }
    render(<Refreshing />)
    expect(bodyRows()).toHaveLength(3)
    const alert = screen.getByRole('alert')
    expect(alert.textContent).toMatch(/Couldn’t refresh\. Showing data from \d\d:\d\d\./)
    expect(alert.textContent).toContain('network down')
    expect(screen.queryByText('3 things')).toBeNull()
    fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByText('3 things')).toBeTruthy()
    expect(bodyRows()).toHaveLength(3)
  })

  it('marks data older than the caller’s limit as stale, with its age, and leaves the count', () => {
    const loadedAt = Math.floor(Date.now() / 1000) - 6 * 60
    const view = render(<DataGrid {...base} count="3 things" status={{ loadedAt, staleAfter: 60 }} />)
    expect(screen.getByText('Updated 6 min ago')).toBeTruthy()
    expect(screen.getByText('3 things')).toBeTruthy()
    view.rerender(<DataGrid {...base} count="3 things" status={{ loadedAt, staleAfter: 3600 }} />)
    expect(screen.queryByText(/Updated/)).toBeNull()
  })

  // Clearing the filters is observed through the rows that come back.
  function Filtered() {
    const [selected, setSelected] = useState('online')
    return <DataGrid {...base} rows={selected ? [] : rows} empty="Nothing here yet."
      filters={{ counted: 'all', fields: [{ key: 'presence', label: 'Presence', options: [], selected, onChange: setSelected }] }} />
  }

  it('tells an empty filtered result from an empty table and offers to clear the filters', () => {
    render(<Filtered />)
    expect(screen.getByText('No things match these filters.')).toBeTruthy()
    expect(screen.queryByText('Nothing here yet.')).toBeNull()
    expect(screen.queryAllByRole('row').filter((r) => r.hasAttribute('data-row'))).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }))
    expect(screen.queryByText('No things match these filters.')).toBeNull()
    expect(rowNames()).toEqual(['alpha', 'beta', 'gamma'])
  })

  // The pressed button leaves with the empty state; focus must land on a control that stays, as it does after removing a chip.
  it('hands focus to Add filter when Clear filters removes the empty filtered state', () => {
    render(<Filtered />)
    const clear = screen.getByRole('button', { name: 'Clear filters' })
    clear.focus()
    fireEvent.click(clear)
    expect(screen.queryByRole('button', { name: 'Clear filters' })).toBeNull()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Add filter' }))
  })
})

describe('DataGrid filter chips', () => {
  const field = (over: Partial<GridFilters['fields'][number]> = {}) => ({
    key: 'presence', label: 'Presence', options: [{ value: 'offline', count: 4 }], selected: '', onChange: () => {}, ...over,
  })
  const open = () => fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))

  // DEFECT (§5b): the default "online" filter matched none of 14 clients, so
  // the option vanished, leaving nothing marked above an empty grid with no
  // indication that a filter was the reason.
  it('keeps the selected option visible when nothing matches it', () => {
    render(<DataGrid {...base} filters={{ counted: 'all', fields: [field({ selected: 'online' })] }} />)
    expect(screen.getByText('Presence: online')).toBeTruthy()
    open()
    const group = screen.getByRole('group', { name: 'Presence' })
    expect(within(group).getByRole('button', { name: /online\s*0/ }).getAttribute('aria-pressed')).toBe('true')
    expect(within(group).getByRole('button', { name: /offline\s*4/ }).getAttribute('aria-pressed')).toBe('false')
  })

  it('says whether counts cover everything or only what is loaded', () => {
    const view = render(<DataGrid {...base} filters={{ counted: 'all', fields: [field()] }} />)
    open()
    expect(screen.getByText(/every matching row/)).toBeTruthy()
    view.rerender(<DataGrid {...base} filters={{ counted: 'loaded', fields: [field()] }} />)
    expect(screen.getByText(/rows loaded here/)).toBeTruthy()
  })

  it('labels each field and exposes its selected option', () => {
    render(<DataGrid {...base} filters={{ counted: 'all', fields: [
      field({ options: [{ value: 'online', count: 3 }], selected: 'online' }),
      field({ key: 'connection', label: 'Connection', options: [{ value: 'wireless', count: 2 }] }),
    ] }} />)
    open()
    const presence = screen.getByRole('group', { name: 'Presence' })
    const connection = screen.getByRole('group', { name: 'Connection' })
    expect(within(presence).getByRole('button', { name: /online/i }).getAttribute('aria-pressed')).toBe('true')
    expect(within(presence).getByRole('button', { name: /All/i }).getAttribute('aria-pressed')).toBe('false')
    expect(within(connection).getByRole('button', { name: /All/i }).getAttribute('aria-pressed')).toBe('true')
  })

  it('applies a value from the panel, removes one from its chip, and clears two or more', () => {
    function Filtered() {
      const [selected, setSelected] = useState({ presence: 'offline', connection: '' })
      return <DataGrid {...base} filters={{ counted: 'all', fields: [
        field({ selected: selected.presence, onChange: (v: string) => setSelected((s) => ({ ...s, presence: v })) }),
        field({
          key: 'connection', label: 'Connection', options: [{ value: 'wireless', count: 2 }], selected: selected.connection,
          onChange: (v: string) => setSelected((s) => ({ ...s, connection: v })),
        }),
      ] }} />
    }
    render(<Filtered />)
    expect(screen.getByText('Presence: offline')).toBeTruthy()
    expect(screen.queryByText(/^Connection: /)).toBeNull()
    expect(screen.queryByRole('button', { name: 'Clear' })).toBeNull()

    open()
    fireEvent.click(screen.getByRole('button', { name: /wireless\s*2/ }))
    expect(screen.getByText('Connection: wireless')).toBeTruthy()
    expect(screen.getByRole('button', { name: /wireless\s*2/ }).getAttribute('aria-pressed')).toBe('true')

    fireEvent.click(screen.getByRole('button', { name: 'Remove filter Presence: offline' }))
    expect(screen.queryByText('Presence: offline')).toBeNull()
    expect(screen.getByText('Connection: wireless')).toBeTruthy()
    // One filter left: removing it is the chip's job, not a Clear button's.
    expect(screen.queryByRole('button', { name: 'Clear' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: /offline\s*4/ }))
    expect(screen.getByText('Presence: offline')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Clear' }))
    expect(screen.queryByText('Presence: offline')).toBeNull()
    expect(screen.queryByText('Connection: wireless')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Clear' })).toBeNull()
  })
})

describe('DataGrid footer', () => {
  const paging = { limit: 100, offset: 0, onLimit: () => {} }

  it('counts from one and does not run past the total', () => {
    const many = Array.from({ length: 100 }, (_, i) => ({ id: `r${i}`, name: `row ${i}`, count: i }))
    render(<DataGrid {...base} rows={many} paging={{ ...paging, total: 13000, onNext: () => {} }} />)
    expect(screen.getByText('1–100 of 13,000')).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Previous' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'Next' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('prints no range for an empty result: neither "1–0" nor a zero as a fact', () => {
    const { container } = render(<DataGrid {...base} rows={[]} paging={{ ...paging, total: 0 }} />)
    expect(container.querySelector('.dg-range')).toBeNull()
    expect(screen.getByText('Nothing to show.')).toBeTruthy()
  })

  it('changes the visible page range when the page size changes', () => {
    const all = Array.from({ length: 300 }, (_, i) => ({ id: `r${i}`, name: `row ${i}`, count: i }))
    function Paged() {
      const [limit, setLimit] = useState(100)
      return <DataGrid {...base} rows={all.slice(0, limit)} paging={{ limit, offset: 0, total: all.length, onLimit: setLimit }} />
    }
    render(<Paged />)
    expect(screen.getByText('1–100 of 300')).toBeTruthy()
    const size = screen.getByRole('combobox', { name: 'Rows per page' }) as HTMLSelectElement
    fireEvent.change(size, { target: { value: '250' } })
    expect(screen.getByText('1–250 of 300')).toBeTruthy()
    expect(size.value).toBe('250')
  })
})

/** The grid under test, wired to the real persistence hook. */
function Grid({ cols = columns }: { cols?: Column<Row>[] }) {
  const [colPrefs, setColPrefs] = useColumnPrefs('test-grid')
  return <DataGrid {...base} columns={cols} prefs={colPrefs} onPrefsChange={setColPrefs} />
}

describe('useColumnPrefs', () => {
  // Reaching for localStorage THROWS in some browsers. The read runs inside a
  // useState initialiser, so an unguarded access does not lose a preference:
  // it unmounts the screen.
  it('still shows the table and takes column changes while localStorage is unavailable', () => {
    const real = globalThis.localStorage
    // A write that throws inside the click handler is reported to the window, not to the test.
    const uncaught: string[] = []
    const onError = (event: ErrorEvent) => { uncaught.push(event.message); event.preventDefault() }
    window.addEventListener('error', onError)
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('access denied')
      },
    })
    try {
      render(<Grid />)
      expect(headers()).toEqual(['Name', 'ID', 'Count'])
      expect(rowNames()).toEqual(['alpha', 'beta', 'gamma'])
      fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
      fireEvent.click(screen.getByLabelText('ID'))
      expect(headers()).toEqual(['Name', 'Count'])
      expect(uncaught).toEqual([])
    } finally {
      window.removeEventListener('error', onError)
      Object.defineProperty(globalThis, 'localStorage', { value: real, configurable: true })
    }
  })

  it('remembers hidden columns across a remount', () => {
    const { unmount } = render(<Grid />)
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'Count'])

    unmount()
    render(<Grid />)
    expect(headers()).toEqual(['Name', 'Count'])
  })

  // A column hidden and then reordered must come back where it was put, not
  // wherever the built-in order happens to place it.
  it('remembers where a hidden column belongs', () => {
    const { unmount } = render(<Grid />)
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    fireEvent.click(screen.getByLabelText('Move Count up'))
    expect(headers()).toEqual(['Name', 'Count', 'ID'])
    fireEvent.click(screen.getByLabelText('Count'))
    expect(headers()).toEqual(['Name', 'ID'])

    unmount()
    render(<Grid />)
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    fireEvent.click(screen.getByLabelText('Count'))
    expect(headers()).toEqual(['Name', 'Count', 'ID'])
  })

  // Preferences stored by earlier builds: a bare array of hidden keys, then
  // { hidden, order }. Both must still load, and fields this build does not
  // know or cannot use are ignored rather than fatal.
  it('loads preferences stored by earlier builds', () => {
    localStorage.setItem('oonfee.columns.test-grid', '["id"]')
    const first = render(<Grid />)
    expect(headers()).toEqual(['Name', 'Count'])
    first.unmount()

    localStorage.setItem('oonfee.columns.test-grid', JSON.stringify({
      hidden: ['id', 'gone'], order: ['count', 'gone', 'id'], widths: { count: 'wide', id: 120 }, future: { a: 1 },
    }))
    render(<Grid />)
    expect(headers()).toEqual(['Name', 'Count'])
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'Count', 'ID'])
  })
})

describe('useUrlFilters', () => {
  function Probe() {
    const [values, set] = useUrlFilters({ presence: 'online', scope: '' })
    return (
      <>
        <output>{JSON.stringify(values)}</output>
        <button onClick={() => set({ scope: 'upstream' })}>scope</button>
        <button onClick={() => set({ presence: '' })}>clear presence</button>
        <button onClick={() => set({ presence: 'online', scope: '' })}>defaults</button>
      </>
    )
  }
  const shown = () => JSON.parse(screen.getByRole('status').textContent ?? '{}')

  it('reads applied filters from the URL and falls back to the defaults', () => {
    window.history.replaceState(null, '', '/clients?scope=upstream&section=x')
    render(<Probe />)
    expect(shown()).toEqual({ presence: 'online', scope: 'upstream' })
  })

  it('writes only what differs from the default, keeps a cleared default, and leaves other parameters', () => {
    window.history.replaceState(null, '', '/clients?section=x')
    const entries = window.history.length
    render(<Probe />)
    fireEvent.click(screen.getByText('scope'))
    expect(window.location.search).toBe('?section=x&scope=upstream')
    fireEvent.click(screen.getByText('clear presence'))
    expect(window.location.search).toBe('?section=x&scope=upstream&presence=')
    expect(shown()).toEqual({ presence: '', scope: 'upstream' })
    fireEvent.click(screen.getByText('defaults'))
    expect(window.location.pathname + window.location.search).toBe('/clients?section=x')
    // A filter change replaces the entry: Back leaves the list.
    expect(window.history.length).toBe(entries)
  })

  it('follows the URL when history moves', () => {
    render(<Probe />)
    act(() => {
      window.history.replaceState(null, '', '/clients?presence=offline')
      window.dispatchEvent(new PopStateEvent('popstate'))
    })
    expect(shown()).toEqual({ presence: 'offline', scope: '' })
  })
})
