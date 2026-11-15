import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { Banner, Button, DataGrid, FilterRail, Notice, PageHeader, Pager, SlideOver, Stat, Status, Unknown, useColumnPrefs } from './ui'
import type { Column, ColumnPrefs } from './ui'
import { axisLabels, widenTo } from './Chart'
import { axisPercent } from '../lib/format'

/**
 * Component tests for the shared grid.
 *
 * Every case here is anchored to something that actually broke, because a test
 * written from the implementation only asserts that the code does what it does.
 * The ones marked with a defect are from STATUS §5b, found by a human looking
 * at a screen — which is what this file exists to stop being the only way.
 *
 * happy-dom has no layout engine: getBoundingClientRect returns zeros and
 * clientHeight is 0. That rules out testing the row-height and sticky-header
 * defects here, and those are called out below rather than quietly skipped.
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
  { key: 'name', header: 'Name', required: true, render: (r) => r.name },
  { key: 'id', header: 'ID', render: (r) => r.id, sortBy: (r) => r.id },
  {
    key: 'count',
    header: 'Count',
    numeric: true,
    render: (r) => (r.count == null ? <Unknown why="never measured" /> : r.count),
    sortBy: (r) => r.count ?? -1,
  },
]

const noPrefs: ColumnPrefs = { hidden: [], order: [] }

describe('PageHeader', () => {
  it('renders the purpose and a visible action in separate regions, and no heading', () => {
    const onAction = vi.fn()
    const { container } = render(
      <PageHeader
        purpose="Managed inventory and live details."
        actions={<Button onClick={onAction}>Adopt a device</Button>}
      />,
    )

    // The page title lives in the shell's top bar; the header owns no <h1>.
    expect(screen.queryByRole('heading')).toBeNull()
    const header = container.querySelector('.page-header') as HTMLElement
    expect(within(header).getByText('Managed inventory and live details.').closest('.page-header-purpose')).toBeTruthy()
    const action = within(header).getByRole('button', { name: 'Adopt a device' })
    expect(action.closest('.page-header-actions')).toBeTruthy()
    expect(header.querySelector('.page-header-purpose')?.contains(action)).toBe(false)
    fireEvent.click(action)
    expect(onAction).toHaveBeenCalledTimes(1)
  })
})

describe('Status', () => {
  const tone = (value: string) => {
    const { container, unmount } = render(<Status value={value} />)
    const root = container.querySelector('.ui-status') as HTMLElement
    const result = {
      tone: root.getAttribute('data-tone'),
      word: root.querySelector('.ui-status-word')?.textContent,
      dotHidden: root.querySelector('.ui-status-dot')?.getAttribute('aria-hidden'),
    }
    unmount()
    return result
  }

  it('always prints the state as a word beside a dot that is hidden from assistive technology', () => {
    for (const value of ['online', 'offline', 'pending', 'unknown', 'measured']) {
      const state = tone(value)
      expect(state.word).toBe(value)
      expect(state.dotHidden).toBe('true')
    }
  })

  it('colours only non-healthy states; healthy is neutral and anything else is a hollow unknown', () => {
    expect(tone('offline').tone).toBe('critical')
    expect(tone('blocked').tone).toBe('critical')
    expect(tone('pending').tone).toBe('warning')
    expect(tone('ambiguous').tone).toBe('warning')
    expect(tone('online').tone).toBe('neutral')
    expect(tone('wireless').tone).toBe('neutral')
    expect(tone('measured').tone).toBe('accent')
    expect(tone('unknown').tone).toBe('unknown')
    expect(tone('something-new').tone).toBe('unknown')
  })
})

describe('Banner', () => {
  it('leaves short notices unchanged', () => {
    render(<Banner>Nothing changed.</Banner>)
    expect(screen.queryByText(/Show details/)).toBeNull()
    expect(screen.getByText('Nothing changed.')).toBeTruthy()
  })

  it('truncates long notices behind native expandable details without losing content or semantics', () => {
    const notice = 'Topology evidence is incomplete. '.repeat(12)
    render(<div role="alert"><Banner>{notice}</Banner></div>)

    const alert = screen.getByRole('alert')
    const summary = within(alert).getByText('Show details').closest('summary') as HTMLElement
    const details = summary.closest('details') as HTMLDetailsElement
    expect(details.open).toBe(false)
    expect(summary.textContent?.length).toBeLessThan(notice.length)
    expect(alert.textContent).toContain(notice)
    summary.focus()
    expect(document.activeElement).toBe(summary)
    fireEvent.click(summary)
    expect(details.open).toBe(true)
    expect(within(alert).getByText('Hide details')).toBeTruthy()
  })

  it('keeps actionable prompts fully visible', () => {
    render(
      <Banner>
        {'Installing this optional capability changes the router. '.repeat(8)}
        <Button>Review capability</Button>
      </Banner>,
    )
    expect(screen.queryByText(/Show details/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Review capability' })).toBeTruthy()
  })
})

describe('Notice', () => {
  it('compacts routine guidance without weakening disclosure or action semantics', () => {
    render(
      <>
        <Notice
          tone="accent"
          compact
          component="Routine guidance"
          summary="The short explanation stays visible."
          details="The full explanation stays collapsed."
          actions={<Button>Review</Button>}
        />
        <Notice
          compact
          component="Coverage"
          summary="Some evidence is unavailable."
          details="One router did not report."
        />
      </>,
    )

    const info = screen.getByRole('group', { name: 'Information: Routine guidance' })
    const warning = screen.getByRole('group', { name: 'Warning: Coverage' })
    expect(info.getAttribute('data-compact')).toBe('true')
    expect(warning.getAttribute('data-compact')).toBe('true')
    expect(within(info).getByText('Info')).toBeTruthy()
    expect(within(warning).getByText('Warning')).toBeTruthy()
    expect(within(info).getByText('The short explanation stays visible.')).toBeTruthy()

    const disclosures = [info, warning].map((notice) => notice.querySelector('details') as HTMLDetailsElement)
    const controlledIDs = disclosures.map((disclosure) => {
      const toggle = disclosure.querySelector('summary') as HTMLElement
      expect(disclosure.open).toBe(false)
      expect(toggle.getAttribute('aria-expanded')).toBe('false')
      const id = toggle.getAttribute('aria-controls')
      expect(document.getElementById(id!)).toBeTruthy()
      return id
    })
    expect(new Set(controlledIDs).size).toBe(2)
    expect(within(info).getByRole('button', { name: 'Review' }).closest('details')).toBeNull()
  })

  it('keeps summary and live severity semantics visible while details open in a nonmodal dialog', () => {
    render(
      <div role="status" aria-live="polite">
        <Notice
          tone="accent"
          component="Topology"
          summary="Some link evidence is unavailable."
          details="The LLDP source did not report a neighbour on lan3."
          popoverDetails
        />
      </div>,
    )

    expect(screen.getByRole('status').getAttribute('aria-live')).toBe('polite')
    expect(screen.getByRole('group', { name: 'Information: Topology' })).toBeTruthy()
    expect(screen.getByText('Some link evidence is unavailable.')).toBeTruthy()
    const toggle = screen.getByRole('button', { name: 'More information about Topology' })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')

    toggle.focus()
    expect(document.activeElement).toBe(toggle)
    fireEvent.click(toggle, { detail: 0 })
    expect(screen.getByRole('button', { name: 'Hide information about Topology' }).getAttribute('aria-expanded')).toBe('true')
    const dialog = screen.getByRole('dialog', { name: 'Information: Topology' })
    expect(dialog.getAttribute('aria-modal')).toBe('false')
    expect(within(dialog).getByText('The LLDP source did not report a neighbour on lan3.')).toBeTruthy()
  })

  it('keeps warning severity and actions visible while requested guidance opens in a popover', () => {
    render(
      <Notice
        popoverDetails
        component="Optional controller access payload"
        summary="Adoption adds one scoped rpcd ACL file and login."
        details="Exact router changes remain reviewable."
        actions={<Button>Review changes</Button>}
      />,
    )

    const warning = screen.getByRole('group', {
      name: 'Warning: Optional controller access payload',
    })
    expect(warning.querySelector('details')).toBeNull()
    expect(within(warning).getByText('Warning')).toBeTruthy()
    expect(within(warning).getByRole('button', { name: 'Review changes' })).toBeTruthy()
    const trigger = within(warning).getByRole('button', {
      name: 'More information about Optional controller access payload',
    })
    fireEvent.click(trigger, { detail: 0 })
    const dialog = screen.getByRole('dialog', {
      name: 'Warning: Optional controller access payload',
    })
    expect(within(dialog).getByText('Exact router changes remain reviewable.')).toBeTruthy()
    expect(within(dialog).queryByRole('button', { name: 'Review changes' })).toBeNull()
  })

  it('gives adjacent passive information triggers unique accessible names', () => {
    render(
      <>
        <Notice
          tone="accent"
          popoverDetails
          component="Controller sessions"
          summary="Sessions expire automatically."
          details="Session details."
        />
        <Notice
          tone="accent"
          popoverDetails
          component="Account authorization"
          summary="Roles are enforced by the server."
          details="Authorization details."
        />
      </>,
    )

    expect(screen.getByRole('button', {
      name: 'More information about Controller sessions',
    })).toBeTruthy()
    expect(screen.getByRole('button', {
      name: 'More information about Account authorization',
    })).toBeTruthy()
  })

  it('dismisses mouse-opened details on leave but pins keyboard and touch activation', async () => {
    render(
      <Notice
        tone="accent"
        component="Metrics"
        summary="Counts use current scoped evidence."
        details="Offline and unadopted devices are excluded."
        popoverDetails
      />,
    )
    const trigger = screen.getByRole('button', { name: 'More information about Metrics' })
    const region = trigger.closest('.details-popover') as HTMLElement

    fireEvent.pointerEnter(region, { pointerType: 'mouse' })
    expect(screen.queryByRole('dialog')).toBeNull()
    fireEvent.pointerDown(trigger, { pointerType: 'mouse' })
    fireEvent.click(trigger, { detail: 1 })
    expect(screen.getByRole('dialog', { name: 'Information: Metrics' })).toBeTruthy()
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.queryByRole('dialog')).toBeNull()

    fireEvent.click(trigger, { detail: 0 })
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.getByRole('dialog', { name: 'Information: Metrics' })).toBeTruthy()
    fireEvent.keyDown(document, { key: 'Escape' })
    await waitFor(() => expect(document.activeElement).toBe(trigger))
    expect(screen.queryByRole('dialog')).toBeNull()

    fireEvent.pointerDown(trigger, { pointerType: 'touch' })
    fireEvent.click(trigger, { detail: 1 })
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.getByRole('dialog', { name: 'Information: Metrics' })).toBeTruthy()
    fireEvent.pointerDown(document.body)
    expect(screen.queryByRole('dialog')).toBeNull()

    fireEvent.click(trigger, { detail: 0 })
    fireEvent.click(screen.getByRole('button', { name: 'Close Information: Metrics' }))
    await waitFor(() => expect(document.activeElement).toBe(trigger))
  })

  it('opens an active capability plan while keeping consent actions outside it', () => {
    function CapabilityNotice() {
      const [reviewed, setReviewed] = useState(false)
      return (
        <Notice
          tone="accent"
          component="LLDP capability"
          summary="Adds measured wired-neighbour discovery."
          details={reviewed ? 'Install lldpd (84 KiB); rollback removes only this addition.' : 'No router change occurs until a plan is reviewed and accepted.'}
          defaultOpen={reviewed}
          actions={reviewed
            ? <><Button kind="primary">Install capability</Button><Button onClick={() => setReviewed(false)}>Cancel</Button></>
            : <Button onClick={() => setReviewed(true)}>Review</Button>}
        />
      )
    }

    render(<CapabilityNotice />)
    const review = screen.getByRole('button', { name: 'Review' })
    expect(review.closest('details')).toBeNull()
    expect((screen.getByText('More information').closest('details') as HTMLDetailsElement).open).toBe(false)
    expect(screen.queryByRole('dialog')).toBeNull()

    fireEvent.click(review)
    const install = screen.getByRole('button', { name: 'Install capability' })
    const cancel = screen.getByRole('button', { name: 'Cancel' })
    const disclosure = screen.getByText('Hide information').closest('details') as HTMLDetailsElement
    expect(disclosure.open).toBe(true)
    expect(install.closest('details')).toBeNull()
    expect(cancel.closest('details')).toBeNull()
    expect(within(disclosure).getByText(/Install lldpd/)).toBeTruthy()
    expect(screen.queryByRole('dialog')).toBeNull()

    fireEvent.click(cancel)
    expect((screen.getByText('More information').closest('details') as HTMLDetailsElement).open).toBe(false)
  })
})

describe('SlideOver', () => {
  it('keeps keyboard focus inside, preserves it across renders, and restores the opener', () => {
    function Example() {
      const [open, setOpen] = useState(false)
      const [checked, setChecked] = useState(false)
      return (
        <>
          <button onClick={() => setOpen(true)}>Open panel</button>
          {open && (
            <SlideOver title="Policy details" onClose={() => setOpen(false)}>
              <label>
                <input
                  type="checkbox"
                  checked={checked}
                  onChange={(event) => setChecked(event.target.checked)}
                />
                Destination
              </label>
              <button>Last action</button>
            </SlideOver>
          )}
        </>
      )
    }

    render(<Example />)
    const opener = screen.getByText('Open panel')
    opener.focus()
    fireEvent.click(opener)

    const dialog = screen.getByRole('dialog', { name: 'Policy details' })
    const close = within(dialog).getByRole('button', { name: 'Close' })
    const checkbox = within(dialog).getByRole('checkbox')
    const last = within(dialog).getByText('Last action')
    expect(document.activeElement).toBe(close)

    last.focus()
    fireEvent.keyDown(window, { key: 'Tab' })
    expect(document.activeElement).toBe(close)
    fireEvent.keyDown(window, { key: 'Tab', shiftKey: true })
    expect(document.activeElement).toBe(last)

    checkbox.focus()
    fireEvent.click(checkbox)
    expect(document.activeElement).toBe(checkbox)

    fireEvent.keyDown(window, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.activeElement).toBe(opener)
  })

  it('leaves Escape and Tab alone when something opened over it already handled the key', () => {
    const onClose = vi.fn()
    render(
      <>
        <button>Outside</button>
        <SlideOver title="Details" onClose={onClose}><button>Inside</button></SlideOver>
      </>,
    )
    const outside = screen.getByText('Outside')

    // A disclosure opened over the panel takes the key first and marks it handled.
    const takeKey = (event: KeyboardEvent) => event.preventDefault()
    document.addEventListener('keydown', takeKey)
    outside.focus()
    fireEvent.keyDown(outside, { key: 'Tab' })
    expect(document.activeElement).toBe(outside)
    fireEvent.keyDown(outside, { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
    document.removeEventListener('keydown', takeKey)

    // Unhandled, a Tab from outside is pulled into the panel and Escape closes it.
    fireEvent.keyDown(outside, { key: 'Tab' })
    expect(document.activeElement).not.toBe(outside)
    fireEvent.keyDown(outside, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('traps nothing and ignores Escape while its page is inert (the navigation drawer is open over it)', () => {
    const onClose = vi.fn()
    render(
      <>
        <button>Outside</button>
        <div inert><SlideOver title="Details" onClose={onClose}><button>Inside</button></SlideOver></div>
      </>,
    )
    const outside = screen.getByText('Outside')
    outside.focus()
    // Not prevented: the browser moves focus, the panel does not take it.
    expect(fireEvent.keyDown(outside, { key: 'Tab' })).toBe(true)
    expect(document.activeElement).toBe(outside)
    fireEvent.keyDown(outside, { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
  })
})

function headers(): string[] {
  return screen
    .getAllByRole('columnheader')
    .map((th) => th.textContent?.replace(/[↑↓]/g, '').trim() ?? '')
}

function bodyRows(): HTMLElement[] {
  return screen.getAllByRole('row').filter((r) => r.hasAttribute('data-row'))
}

describe('DataGrid', () => {
  it('renders every row while the grid is small', () => {
    render(<DataGrid rows={rows} columns={columns} rowKey={(r) => r.id} />)
    expect(bodyRows()).toHaveLength(3)
  })

  // A grid of 13,000 clients must not put 13,000 rows in the DOM. There is no
  // layout here, so the window resolves to its overscan — which is the point:
  // what is asserted is that windowing ENGAGED, not the exact count.
  it('windows a large grid instead of rendering all of it', () => {
    const many = Array.from({ length: 400 }, (_, i) => ({
      id: `r${i}`,
      name: `row ${i}`,
      count: i,
    }))
    render(<DataGrid rows={many} columns={columns} rowKey={(r) => r.id} />)
    const drawn = bodyRows().length
    expect(drawn).toBeGreaterThan(0)
    expect(drawn).toBeLessThan(many.length)
  })

  it('hides a column the preferences hide, and keeps required ones', () => {
    render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(r) => r.id}
        prefs={{ hidden: ['id', 'name'], order: [] }}
        onPrefsChange={() => {}}
      />,
    )
    // `name` is required, so hiding it is not honoured: a grid of attributes
    // belonging to nothing is worse than a grid with an unwanted column.
    expect(headers()).toEqual(['Name', 'Count'])
  })

  it('applies a saved column order', () => {
    render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(r) => r.id}
        prefs={{ hidden: [], order: ['count', 'name', 'id'] }}
        onPrefsChange={() => {}}
      />,
    )
    expect(headers()).toEqual(['Count', 'Name', 'ID'])
  })

  // The reorder controls must hand back the FULL key list, hidden columns
  // included. Rewriting only the visible ones loses the hidden ones' places, so
  // unhiding a column later drops it somewhere the operator never chose.
  it('reorders through the picker and keeps hidden columns in the order', () => {
    const onPrefsChange = vi.fn()
    render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(r) => r.id}
        prefs={{ hidden: ['id'], order: [] }}
        onPrefsChange={onPrefsChange}
      />,
    )
    fireEvent.click(screen.getByText(/Customize columns/))
    fireEvent.click(screen.getByLabelText('Move Name right'))

    expect(onPrefsChange).toHaveBeenCalledTimes(1)
    const next = onPrefsChange.mock.calls[0][0] as ColumnPrefs
    expect(next.order).toContain('id')
    expect(next.order).toHaveLength(columns.length)
    expect(next.hidden).toEqual(['id'])
  })

  // fireEvent.dragStart dispatches the event whatever the DOM says, so every
  // other drag test here passes on a header a real mouse could never pick up.
  // The `draggable` attribute is the thing a browser actually consults, so it
  // gets asserted directly.
  //
  // This is not hypothetical: the Devices grid shipped without column prefs, so
  // its headers were draggable={false} and dragging one did nothing at all —
  // no reorder, no picker, not even the tooltip that says dragging is possible.
  // Found by a person trying it, which is the only way it could have been.
  it('marks headers draggable only when reordering is actually wired up', () => {
    const { unmount } = render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(r) => r.id}
        prefs={noPrefs}
        onPrefsChange={vi.fn()}
      />,
    )
    for (const th of screen.getAllByRole('columnheader')) {
      expect(th.getAttribute('draggable')).toBe('true')
      expect(th.getAttribute('title')).toMatch(/drag/i)
    }
    unmount()

    // And a grid with no prefs must not advertise a drag it cannot perform.
    render(<DataGrid rows={rows} columns={columns} rowKey={(r) => r.id} />)
    for (const th of screen.getAllByRole('columnheader')) {
      expect(th.getAttribute('draggable')).not.toBe('true')
      expect(th.getAttribute('title')).toBeNull()
    }
  })

  // A drag that lands must not also sort the column it landed on. Getting this
  // wrong means every reorder silently re-sorts the grid.
  it('does not sort the column a drag was dropped onto', () => {
    const onPrefsChange = vi.fn()
    render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(r) => r.id}
        prefs={noPrefs}
        onPrefsChange={onPrefsChange}
      />,
    )
    const [nameTh, idTh] = screen.getAllByRole('columnheader')
    fireEvent.dragStart(nameTh, {
      dataTransfer: { effectAllowed: '', setData: vi.fn() },
    })
    fireEvent.drop(idTh)
    fireEvent.click(within(idTh).getByRole('button')) // some browsers emit this after a drop

    expect(onPrefsChange).toHaveBeenCalledTimes(1)
    // No sort indicator anywhere: the click was swallowed.
    expect(headers().join(' ')).not.toMatch(/[↑↓]/)
  })

  it('sorts through a native keyboard button and reports the direction', () => {
    render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(r) => r.id}
        prefs={noPrefs}
        onPrefsChange={() => {}}
      />,
    )
    const idHeader = () => screen.getAllByRole('columnheader')[1]
    const idButton = () => within(idHeader()).getByRole('button')
    expect(idHeader().getAttribute('aria-sort')).toBe('none')
    fireEvent.click(idButton())
    expect(bodyRows()[0].textContent).toContain('alpha')
    expect(idHeader().getAttribute('aria-sort')).toBe('ascending')
    fireEvent.click(idButton())
    expect(bodyRows()[0].textContent).toContain('gamma')
    expect(idHeader().getAttribute('aria-sort')).toBe('descending')
    expect(idHeader().textContent).toMatch(/↓/)
  })

  it('opens an actionable row from Enter or Space without stealing child controls', () => {
    const open = vi.fn()
    const child = vi.fn()
    const interactive: Column<Row>[] = [
      columns[0],
      {
        key: 'action',
        header: 'Action',
        render: () => <button onClick={child}>Child action</button>,
      },
    ]
    render(
      <DataGrid
        rows={[rows[0]]}
        columns={interactive}
        rowKey={(row) => row.id}
        onRowClick={open}
      />,
    )
    const row = bodyRows()[0]
    expect(row.tabIndex).toBe(0)

    row.focus()
    fireEvent.keyDown(row, { key: 'Enter' })
    fireEvent.keyDown(row, { key: ' ' })
    expect(open).toHaveBeenCalledTimes(2)

    const button = within(row).getByRole('button', { name: 'Child action' })
    fireEvent.click(button)
    fireEvent.keyDown(button, { key: 'Enter' })
    expect(child).toHaveBeenCalledTimes(1)
    expect(open).toHaveBeenCalledTimes(2)
  })

  it('optionally names the table and exposes total row positions', () => {
    render(
      <DataGrid
        rows={rows}
        columns={columns}
        rowKey={(row) => row.id}
        tableLabel="Inventory devices"
        totalRows={1000}
        rowOffset={40}
      />,
    )
    const table = screen.getByRole('table', { name: 'Inventory devices' })
    expect(table.getAttribute('aria-rowcount')).toBe('1001')
    expect(bodyRows().map((row) => row.getAttribute('aria-rowindex'))).toEqual([
      '42', '43', '44',
    ])
  })

  // UI-SPEC §7: an unknown value and a zero are different claims, and a grid
  // that renders both as blank-ish makes the difference unrecoverable.
  it('distinguishes an unknown value from a zero', () => {
    render(<DataGrid rows={rows} columns={columns} rowKey={(r) => r.id} />)
    const [, beta, gamma] = bodyRows()
    expect(within(beta).getByRole('button', { name: 'Unknown: never measured' })).toBeTruthy()
    expect(gamma.textContent).toContain('0')
    expect(within(gamma).queryByRole('button', { name: /Unknown/ })).toBeNull()
  })

  it('shows the empty message rather than an empty table', () => {
    render(
      <DataGrid
        rows={[]}
        columns={columns}
        rowKey={(r) => r.id}
        empty="Nothing here yet."
      />,
    )
    expect(screen.getByText('Nothing here yet.')).toBeTruthy()
    expect(screen.queryAllByRole('columnheader')).toHaveLength(0)
  })
})

describe('FilterRail', () => {
  // DEFECT (§5b): the default "online" filter matched none of 14 clients, so
  // the option vanished from the rail — leaving nothing highlighted above an
  // empty grid, with no indication that a filter was the reason.
  it('keeps the selected option visible when nothing matches it', () => {
    render(
      <FilterRail
        counted="all"
        groups={[
          {
            label: 'Presence',
            options: [{ value: 'offline', count: 4 }],
            selected: 'online',
            onChange: () => {},
          },
        ]}
      />,
    )
    expect(screen.getByText('online')).toBeTruthy()
    expect(screen.getByText('offline')).toBeTruthy()
  })

  it('says whether counts cover everything or only what is loaded', () => {
    const { rerender } = render(
      <FilterRail
        counted="all"
        groups={[
          { label: 'Scope', options: [], selected: '', onChange: () => {} },
        ]}
      />,
    )
    expect(screen.getByText(/every matching row/)).toBeTruthy()
    rerender(
      <FilterRail
        counted="loaded"
        groups={[
          { label: 'Scope', options: [], selected: '', onChange: () => {} },
        ]}
      />,
    )
    expect(screen.getByText(/rows loaded here/)).toBeTruthy()
  })

  it('labels each option group and exposes its selected option', () => {
    render(
      <FilterRail
        counted="all"
        groups={[
          {
            label: 'Presence',
            options: [{ value: 'online', count: 3 }],
            selected: 'online',
            onChange: () => {},
          },
          {
            label: 'Connection',
            options: [{ value: 'wireless', count: 2 }],
            selected: '',
            onChange: () => {},
          },
        ]}
      />,
    )
    const presence = screen.getByRole('group', { name: 'Presence' })
    const connection = screen.getByRole('group', { name: 'Connection' })
    expect(within(presence).getByRole('button', { name: /online/i }).getAttribute('aria-pressed')).toBe('true')
    expect(within(presence).getByRole('button', { name: /All/i }).getAttribute('aria-pressed')).toBe('false')
    expect(within(connection).getByRole('button', { name: /All/i }).getAttribute('aria-pressed')).toBe('true')
  })
})

describe('Unknown', () => {
  it('exposes the reason to assistive technology and on focus or click', () => {
    render(<Unknown why="the source did not answer" />)
    const trigger = screen.getByRole('button', {
      name: 'Unknown: the source did not answer',
    })
    expect(trigger.getAttribute('aria-expanded')).toBe('false')

    fireEvent.focus(trigger)
    expect(screen.getByRole('tooltip').textContent).toBe('the source did not answer')
    expect(trigger.getAttribute('aria-expanded')).toBe('true')

    fireEvent.keyDown(trigger, { key: 'Escape' })
    expect(screen.queryByRole('tooltip')).toBeNull()

    fireEvent.click(trigger)
    expect(screen.getByRole('tooltip').textContent).toBe('the source did not answer')
    fireEvent.blur(trigger)
    expect(screen.queryByRole('tooltip')).toBeNull()
  })
})

describe('Pager', () => {
  it('counts from one and does not run past the total', () => {
    render(<Pager total={13000} limit={100} offset={0} onChange={() => {}} />)
    expect(screen.getByText(/1–100 of 13,000/)).toBeTruthy()
  })

  it('reports an empty result as 0 rather than 1–0', () => {
    render(<Pager total={0} limit={100} offset={0} onChange={() => {}} />)
    expect(screen.getByText(/0 of 0/)).toBeTruthy()
  })
})

describe('Stat', () => {
  // A count that excludes something has to say so next to itself. The dashboard
  // scopes "Devices on the LAN" to this network, and without the sub-line the
  // number is simply smaller than the previous build's with nothing to
  // distinguish a correct rescoping from lost devices.
  it('renders the sub-line naming what a number leaves out', () => {
    render(<Stat label="Devices on the LAN" value={3} sub="7 upstream not counted" />)
    expect(screen.getByText('7 upstream not counted')).toBeTruthy()
  })

  it('omits the sub-line entirely when there is nothing to add', () => {
    const { container } = render(<Stat label="Devices online" value="2/2" />)
    expect(container.textContent).toBe('Devices online2/2')
  })
})

describe('useColumnPrefs', () => {
  // Reaching for localStorage THROWS in some browsers — Safari's private mode
  // historically, and any profile with site data blocked. The read runs inside
  // a useState initialiser, so an unguarded access does not lose a preference:
  // it unmounts the screen. Found by the test environment, which supplies a
  // localStorage object with none of the Storage methods on it.
  it('renders when localStorage is unavailable', () => {
    const real = globalThis.localStorage
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      get() {
        throw new Error('access denied')
      },
    })
    try {
      expect(() =>
        render(<Grid prefs />),
      ).not.toThrow()
    } finally {
      Object.defineProperty(globalThis, 'localStorage', {
        value: real,
        configurable: true,
      })
    }
  })

  it('remembers hidden columns across a remount', () => {
    const { unmount } = render(<Grid prefs />)
    fireEvent.click(screen.getByText(/Customize columns/))
    fireEvent.click(screen.getByLabelText('ID'))
    expect(headers()).toEqual(['Name', 'Count'])

    unmount()
    render(<Grid prefs />)
    expect(headers()).toEqual(['Name', 'Count'])
  })

  // A column hidden and then reordered must come back where it was put, not
  // wherever the built-in order happens to place it.
  it('remembers where a hidden column belongs', () => {
    const { unmount } = render(<Grid prefs />)
    fireEvent.click(screen.getByText(/Customize columns/))
    // Move Count to the front while everything is visible, then hide it.
    fireEvent.click(screen.getByLabelText('Move Count left'))
    fireEvent.click(screen.getByLabelText('Move Count left'))
    expect(headers()).toEqual(['Count', 'Name', 'ID'])
    fireEvent.click(screen.getByLabelText('Count'))
    expect(headers()).toEqual(['Name', 'ID'])

    unmount()
    render(<Grid prefs />)
    fireEvent.click(screen.getByText(/Customize columns/))
    fireEvent.click(screen.getByLabelText('Count'))
    expect(headers()).toEqual(['Count', 'Name', 'ID'])
  })
})

/** The grid under test, wired to the real persistence hook. */
function Grid({ prefs }: { prefs: boolean }) {
  const [colPrefs, setColPrefs] = useColumnPrefs('test-grid')
  return (
    <DataGrid
      rows={rows}
      columns={columns}
      rowKey={(r) => r.id}
      prefs={prefs ? colPrefs : undefined}
      onPrefsChange={prefs ? setColPrefs : undefined}
    />
  )
}

describe('axisLabels', () => {
  // The user-visible property, and the one a formatter test cannot reach: the
  // AXIS has to tell the formatter how far apart its ticks are. The percent formatter
  // passed its own tests the whole time while the chart called it with no step,
  // so every tick still collapsed to the same string on screen.
  it('gives the formatter the tick spacing, so labels stay distinct', () => {
    const labels = axisLabels([62.8, 63.0, 63.2], axisPercent)
    expect(new Set(labels).size).toBe(3)
    expect(labels[0]).toBe('62.8%')
  })

  it('does not add precision when the ticks are far apart', () => {
    expect(axisLabels([20, 40, 60], axisPercent)).toEqual(['20%', '40%', '60%'])
  })

  // A single tick has no spacing to derive anything from, and must not divide
  // by a gap that does not exist.
  it('survives an axis with one tick', () => {
    expect(axisLabels([63.2], axisPercent)).toEqual(['63%'])
  })
})

describe('widenTo', () => {
  // uPlot fits the axis to the data, so a series that barely moves is magnified
  // until its rounding noise fills the chart. Channel occupancy sitting between
  // 63.020% and 63.030% was drawn as a dramatic climb, with three-decimal
  // labels too wide for the gutter and clipped on screen to "i3.030%".
  it('stops a flat series being magnified into a trend', () => {
    const [lo, hi] = widenTo(63.02, 63.03, 1)
    expect(hi - lo).toBeCloseTo(1)
    // Still centred on the data, so the flat line sits in the middle.
    expect((lo + hi) / 2).toBeCloseTo(63.025)
    // And the labels that come out of it are narrow enough to render.
    expect(axisLabels([lo, (lo + hi) / 2, hi], axisPercent).every((s) => s.length <= 7)).toBe(true)
  })

  it('leaves a range that is already wide enough alone', () => {
    expect(widenTo(60, 80, 1)).toEqual([60, 80])
  })

  // Percentages and rates cannot go negative, so widening near zero must not
  // draw axis room for values that cannot occur.
  it('does not open a negative floor', () => {
    const [lo, hi] = widenTo(0.1, 0.2, 1)
    expect(lo).toBe(0)
    expect(hi).toBeGreaterThanOrEqual(1)
  })
})
