import { act, render } from '@testing-library/react'
import { StrictMode } from 'react'
import { expect, it, vi } from 'vitest'
import { PropertyPanel } from './PropertyPanel'

// Closing a modal panel hands the focus back to its opener, frame after frame,
// while the content behind is still inert and refuses it. If the screen puts
// the focus somewhere meanwhile (a note saying where the panel's subject
// went), a later frame must leave it there rather than pull it back.
it('stops handing the focus back once something else has taken it', async () => {
  vi.useFakeTimers({ toFake: ['requestAnimationFrame'] })
  try {
    const opener = document.createElement('button')
    opener.textContent = 'Home'
    const note = document.createElement('p')
    note.tabIndex = -1
    document.body.append(opener, note)
    opener.focus()
    const view = render(<PropertyPanel name="Home" onClose={() => {}}><p>Body</p></PropertyPanel>)
    expect(document.activeElement?.textContent).toBe('Home')
    expect(document.activeElement).not.toBe(opener)

    // Inert behind the modal: the opener cannot take the focus yet.
    opener.disabled = true
    view.unmount()
    expect(document.activeElement).toBe(document.body)
    note.focus()
    opener.disabled = false
    act(() => { vi.advanceTimersToNextFrame() })
    expect(document.activeElement).toBe(note)
    opener.remove()
    note.remove()
  } finally {
    vi.useRealTimers()
  }
})

// A docked panel whose subject disappears while the reader has tabbed on to
// another control of the page: the focus stays on that control, at the first
// try as at later ones, rather than going back to the opener.
it('leaves the focus on a control outside the panel when it closes', () => {
  const opener = document.createElement('button')
  opener.textContent = 'Home'
  const other = document.createElement('button')
  other.textContent = 'Add network'
  document.body.append(opener, other)
  opener.focus()
  const view = render(<PropertyPanel name="Home" onClose={() => {}}><p>Body</p></PropertyPanel>)
  other.focus()
  view.unmount()
  expect(document.activeElement).toBe(other)
  opener.remove()
  other.remove()
})

// Opening is not closing: an effect cleanup while the panel is still on the
// page (StrictMode rehearses an unmount, as the dev build does on every open)
// must not hand focus to the opener, whose focus handlers would then fire.
it('does not give the opener focus while the panel opens', () => {
  const opener = document.createElement('button')
  opener.textContent = 'Home'
  document.body.append(opener)
  opener.focus()
  let focused = 0
  opener.addEventListener('focus', () => { focused++ })
  render(<StrictMode><PropertyPanel name="Home" onClose={() => {}}><p>Body</p></PropertyPanel></StrictMode>)
  expect(focused).toBe(0)
  expect(document.activeElement?.textContent).toBe('Home')
  expect(document.activeElement).not.toBe(opener)
  opener.remove()
})
