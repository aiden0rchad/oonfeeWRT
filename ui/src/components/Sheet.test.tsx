import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'

import { Sheet } from './Sheet'

describe('Sheet', () => {
  it('is a modal dialog named by its title, focused on opening, with a close button', () => {
    render(<Sheet title="A task" onClose={vi.fn()}><button>Inside</button></Sheet>)
    const dialog = screen.getByRole('dialog', { name: 'A task' })
    expect(dialog.getAttribute('aria-modal')).toBe('true')
    expect(document.activeElement).toBe(screen.getByRole('heading', { level: 2, name: 'A task' }))
    expect(screen.getByRole('button', { name: 'Close' })).toBeTruthy()
  })

  it('closes on Escape and on the close button, not on a key another layer already took', () => {
    const onClose = vi.fn()
    render(<Sheet title="A task" onClose={onClose}><button>Inside</button></Sheet>)
    const taken = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    taken.preventDefault()
    window.dispatchEvent(taken)
    expect(onClose).not.toHaveBeenCalled()
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalledTimes(2)
  })

  it('keeps Tab inside: the last control wraps to the first and Shift+Tab from the title wraps to the last', () => {
    render(<Sheet title="A task" onClose={vi.fn()}><input aria-label="First" /><button>Last</button></Sheet>)
    const close = screen.getByRole('button', { name: 'Close' })
    const last = screen.getByRole('button', { name: 'Last' })
    last.focus()
    fireEvent.keyDown(window, { key: 'Tab' })
    expect(document.activeElement).toBe(close)
    fireEvent.keyDown(window, { key: 'Tab', shiftKey: true })
    expect(document.activeElement).toBe(last)
  })

  it('keeps the focused control focused when the content re-renders', () => {
    function Example() {
      const [checked, setChecked] = useState(false)
      return (
        <Sheet title="A task" onClose={vi.fn()}>
          <label><input type="checkbox" checked={checked} onChange={(event) => setChecked(event.target.checked)} />Destination</label>
        </Sheet>
      )
    }
    render(<Example />)
    const checkbox = screen.getByRole('checkbox', { name: 'Destination' })
    checkbox.focus()
    fireEvent.click(checkbox)
    expect((checkbox as HTMLInputElement).checked).toBe(true)
    expect(document.activeElement).toBe(checkbox)
  })

  it('pulls a Tab from outside back in, but leaves a key another layer already handled alone', () => {
    const onClose = vi.fn()
    render(<><button>Outside</button><Sheet title="A task" onClose={onClose}><button>Inside</button></Sheet></>)
    const outside = screen.getByRole('button', { name: 'Outside' })
    const takeKey = (event: KeyboardEvent) => event.preventDefault()
    document.addEventListener('keydown', takeKey)
    outside.focus()
    fireEvent.keyDown(outside, { key: 'Tab' })
    expect(document.activeElement).toBe(outside)
    document.removeEventListener('keydown', takeKey)
    fireEvent.keyDown(outside, { key: 'Tab' })
    expect(screen.getByRole('dialog', { name: 'A task' }).contains(document.activeElement)).toBe(true)
  })

  it('traps nothing and ignores Escape while its page is inert (a drawer or menu is open over it)', () => {
    const onClose = vi.fn()
    render(<><button>Outside</button><div inert><Sheet title="A task" onClose={onClose}><button>Inside</button></Sheet></div></>)
    const outside = screen.getByRole('button', { name: 'Outside' })
    outside.focus()
    expect(fireEvent.keyDown(outside, { key: 'Tab' })).toBe(true)
    expect(document.activeElement).toBe(outside)
    fireEvent.keyDown(outside, { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
  })

  it('does not close while closable is false, and says so on its close button', () => {
    const onClose = vi.fn()
    render(<Sheet title="A task" onClose={onClose} closable={false}><p>Working</p></Sheet>)
    fireEvent.keyDown(window, { key: 'Escape' })
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    fireEvent.mouseDown(document.querySelector('[data-sheet-scrim]')!)
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Close' }).getAttribute('aria-disabled')).toBe('true')
  })

  it('gives focus back to what opened it', () => {
    const opener = document.createElement('button')
    document.body.append(opener)
    opener.focus()
    const view = render(<Sheet title="A task" onClose={vi.fn()}><p>Body</p></Sheet>)
    expect(document.activeElement).not.toBe(opener)
    view.unmount()
    expect(document.activeElement).toBe(opener)
    opener.remove()
  })
})
