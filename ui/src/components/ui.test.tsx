import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { Banner, Button, DetailsPopover, HOVER_DISMISS_GRACE_MS, Notice, Status, Unknown } from './ui'
import { axisLabels, widenTo } from './Chart'
import { axisPercent } from '../lib/format'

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
    // A grace to cross the gap to the panel: coming back within it keeps the panel open.
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    expect(screen.getByRole('dialog', { name: 'Information: Metrics' })).toBeTruthy()
    fireEvent.pointerEnter(region, { pointerType: 'mouse' })
    await new Promise((resolve) => setTimeout(resolve, HOVER_DISMISS_GRACE_MS + 50))
    expect(screen.getByRole('dialog', { name: 'Information: Metrics' })).toBeTruthy()
    fireEvent.pointerLeave(region, { pointerType: 'mouse' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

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

  it('closes one layer per Escape: a focused explanation takes the key, a hovered one yields to the focused layer', () => {
    const outer = vi.fn()
    render(
      <div onKeyDown={(event) => { if (event.key === 'Escape') outer() }}>
        <input aria-label="Filter" />
        <Unknown why="no access point reports this client" />
      </div>,
    )
    const trigger = screen.getByRole('button', { name: /^Unknown:/ })
    act(() => trigger.focus())
    expect(screen.getByRole('tooltip')).toBeTruthy()
    fireEvent.keyDown(trigger, { key: 'Escape' })
    expect(screen.queryByRole('tooltip')).toBeNull()
    expect(outer).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(trigger)
    // Closed, the explanation lets the next Escape reach the layer around it.
    fireEvent.keyDown(trigger, { key: 'Escape' })
    expect(outer).toHaveBeenCalledTimes(1)

    // Open by hover while another control has focus: that control's layer takes the Escape.
    const filter = screen.getByRole('textbox', { name: 'Filter' })
    act(() => filter.focus())
    fireEvent.mouseEnter(trigger)
    expect(screen.getByRole('tooltip')).toBeTruthy()
    fireEvent.keyDown(filter, { key: 'Escape' })
    expect(outer).toHaveBeenCalledTimes(2)
    expect(screen.getByRole('tooltip')).toBeTruthy()
  })

  it('keeps a hovered explanation open while the pointer crosses to it, and closes it after the grace', () => {
    vi.useFakeTimers()
    try {
      render(<Unknown why="no access point reports this client" />)
      const trigger = screen.getByRole('button', { name: /^Unknown:/ })
      fireEvent.mouseEnter(trigger)
      fireEvent.pointerLeave(trigger.parentElement!, { pointerType: 'mouse' })
      vi.advanceTimersByTime(HOVER_DISMISS_GRACE_MS - 50)
      const bubble = screen.getByRole('tooltip')
      fireEvent.pointerEnter(bubble.parentElement!, { pointerType: 'mouse' })
      vi.advanceTimersByTime(HOVER_DISMISS_GRACE_MS * 2)
      expect(screen.getByRole('tooltip')).toBe(bubble)
      fireEvent.pointerLeave(trigger.parentElement!, { pointerType: 'mouse' })
      act(() => { vi.advanceTimersByTime(HOVER_DISMISS_GRACE_MS) })
      expect(screen.queryByRole('tooltip')).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })
})

// A popover inside a fixed box (a sheet, a docked panel) is clipped by that box's own overflow, and by nothing above
// it: no ancestor of a fixed box scrolls it. happy-dom has no layout, so each box's rectangle is given here and the
// check rests on those boxes alone (there is nothing to probe for what is drawn on top). happy-dom also reports no
// overflow value, so every box counts as clipping: a box not named here gets a rectangle that clips nothing.
describe('DetailsPopover inside a fixed box', () => {
  const rects = new Map<string, { top: number; bottom: number }>()
  afterEach(() => {
    vi.restoreAllMocks()
    rects.clear()
    delete (document.documentElement as { clientWidth?: unknown }).clientWidth
  })

  function mount() {
    Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1280 })
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(240)
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const r = rects.get(this.dataset.box ?? (this.matches('.details-popover-trigger') ? 'trigger' : '')) ?? { top: -1e5, bottom: 1e5 }
      return { x: 0, y: r.top, left: 0, right: 400, width: 400, top: r.top, bottom: r.bottom, height: r.bottom - r.top, toJSON: () => ({}) } as DOMRect
    })
    render(
      <div data-box="page" style={{ overflow: 'hidden' }}>
        <div data-box="sheet" style={{ position: 'fixed', overflow: 'auto' }}>
          <DetailsPopover triggerLabel="Why?" title="Reason">The source did not answer.</DetailsPopover>
          <button type="button" data-box="neighbour">Next row</button>
          <button type="button" data-box="far">Earlier row</button>
        </div>
      </div>,
    )
    const trigger = screen.getByRole('button', { name: 'Why?' })
    // By keyboard (no click detail), so focus goes into the panel and has somewhere to come back from.
    fireEvent.click(trigger, { detail: 0 })
    return trigger
  }
  const moveTrigger = (top: number) => {
    rects.set('trigger', { top, bottom: top + 20 })
    fireEvent.scroll(document.querySelector('[data-box="sheet"]')!)
  }

  it('closes when the trigger scrolls out of the fixed box itself, giving focus to a control still in it', async () => {
    rects.set('page', { top: 0, bottom: 2000 })
    rects.set('sheet', { top: 100, bottom: 300 })
    rects.set('trigger', { top: 150, bottom: 170 })
    rects.set('neighbour', { top: 260, bottom: 280 })
    const trigger = mount()
    const close = screen.getByRole('button', { name: 'Close Reason' })
    await waitFor(() => expect(document.activeElement).toBe(close))
    moveTrigger(200)
    expect(trigger.getAttribute('aria-expanded')).toBe('true')
    // Below the sheet's foot but well inside the window: the sheet's own overflow hides it. The reader's scroll is
    // kept, so focus goes to the control in sight rather than to the unseen trigger.
    moveTrigger(320)
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Next row' }))
  })

  it('gives focus back to the unseen trigger only when no other control is in sight', async () => {
    rects.set('page', { top: 0, bottom: 2000 })
    rects.set('sheet', { top: 100, bottom: 300 })
    rects.set('trigger', { top: 150, bottom: 170 })
    rects.set('neighbour', { top: 340, bottom: 360 })
    const trigger = mount()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close Reason' })))
    moveTrigger(320)
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger)
  })

  it('gives focus to a control seen whole rather than a nearer one cut off by the box', async () => {
    rects.set('page', { top: 0, bottom: 2000 })
    rects.set('sheet', { top: 100, bottom: 300 })
    rects.set('trigger', { top: 150, bottom: 170 })
    // Nearer to where the trigger went, but its foot runs past the sheet's: only its top 30 px show.
    rects.set('neighbour', { top: 270, bottom: 310 })
    rects.set('far', { top: 200, bottom: 220 })
    const trigger = mount()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close Reason' })))
    moveTrigger(320)
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Earlier row' }))
  })

  it('takes a control seen at its middle when none is seen whole, but not one of which only a sliver shows', async () => {
    rects.set('page', { top: 0, bottom: 2000 })
    rects.set('sheet', { top: 100, bottom: 300 })
    rects.set('trigger', { top: 150, bottom: 170 })
    rects.set('neighbour', { top: 290, bottom: 310 }) // 10 px show: its middle is at the sheet's foot
    rects.set('far', { top: 60, bottom: 160 }) // its lower 60 px show, middle included
    const trigger = mount()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close Reason' })))
    moveTrigger(320)
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Earlier row' }))
  })

  it('does not count a control as seen whole when a bar is drawn over one of its edges', async () => {
    rects.set('page', { top: 0, bottom: 2000 })
    rects.set('sheet', { top: 100, bottom: 300 })
    rects.set('trigger', { top: 150, bottom: 170 })
    // Nearer, and inside the sheet, but a sticky header is drawn over its top edge; its middle still shows.
    rects.set('neighbour', { top: 260, bottom: 280 })
    rects.set('far', { top: 200, bottom: 220 })
    const header = document.createElement('div')
    Object.defineProperty(document, 'elementFromPoint', {
      configurable: true,
      value: (_x: number, y: number) => {
        if (y >= 255 && y <= 262) return header
        for (const box of ['trigger', 'neighbour', 'far']) {
          const r = rects.get(box)!
          if (y >= r.top && y <= r.bottom) {
            return box === 'trigger' ? document.querySelector('.details-popover-trigger') : document.querySelector(`[data-box="${box}"]`)
          }
        }
        return document.body
      },
    })
    try {
      const trigger = mount()
      await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close Reason' })))
      moveTrigger(320)
      expect(trigger.getAttribute('aria-expanded')).toBe('false')
      expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Earlier row' }))
    } finally {
      delete (document as { elementFromPoint?: unknown }).elementFromPoint
    }
  })

  it('ignores the clip of a box above the fixed one, which does not scroll it', () => {
    rects.set('page', { top: 0, bottom: 50 })
    rects.set('sheet', { top: 100, bottom: 300 })
    rects.set('trigger', { top: 150, bottom: 170 })
    const trigger = mount()
    moveTrigger(160)
    expect(trigger.getAttribute('aria-expanded')).toBe('true')
  })
})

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
