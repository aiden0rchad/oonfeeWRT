import { act, render } from '@testing-library/react'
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
