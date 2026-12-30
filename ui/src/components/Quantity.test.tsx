import { describe, expect, it } from 'vitest'
import { render } from '@testing-library/react'
import { Age, Quantity } from './Quantity'

const NB = '\u00a0'
const NOW = new Date(2026, 10, 15, 12, 0, 0).getTime()

describe('Quantity', () => {
  it('splits the value from its unit at the no-break space and keeps the text unchanged', () => {
    const { container } = render(<Quantity text={`49.9${NB}Mbps`} />)
    expect(container.querySelector('.quantity-value')?.textContent).toBe('49.9')
    expect(container.querySelector('.quantity-unit')?.textContent).toBe('Mbps')
    expect(container.textContent).toBe(`49.9${NB}Mbps`)
  })

  it('renders a bare number, a percentage and an unknown value without a unit', () => {
    for (const text of ['1,240', '23%', '\u2014']) {
      const { container, unmount } = render(<Quantity text={text} />)
      expect(container.querySelector('.quantity-unit')).toBeNull()
      expect(container.textContent).toBe(text)
      unmount()
    }
  })

  it('sets a percent sign as the unit, with no space before it, only where asked', () => {
    const { container, rerender } = render(<Quantity text="0.3%" percent />)
    expect(container.querySelector('.quantity-value')?.textContent).toBe('0.3')
    expect(container.querySelector('.quantity-unit')?.textContent).toBe('%')
    expect(container.textContent).toBe('0.3%')

    rerender(<Quantity text={'\u2014'} percent />)
    expect(container.querySelector('.quantity-unit')).toBeNull()
    expect(container.textContent).toBe('\u2014')
  })
})

describe('Age', () => {
  it('is a <time> whose title is the exact time', () => {
    const at = new Date(2026, 10, 15, 11, 57, 5).getTime() / 1000
    const { container } = render(<Age seconds={at} now={NOW} />)
    const time = container.querySelector('time')!
    expect(time.textContent).toBe('2 min ago')
    expect(time.getAttribute('title')).toBe('15 Nov, 11:57:05')
    expect(time.getAttribute('datetime')).toBe(new Date(at * 1000).toISOString())
  })

  it('accepts milliseconds', () => {
    const at = new Date(2026, 10, 15, 9, 0, 0).getTime()
    const { container } = render(<Age ms={at} now={NOW} />)
    expect(container.querySelector('time')?.textContent).toBe('3 h ago')
  })

  it('says never for a missing or zero timestamp, with no <time>', () => {
    for (const value of [null, undefined, 0]) {
      const { container, unmount } = render(<Age seconds={value} now={NOW} />)
      expect(container.textContent).toBe('never')
      expect(container.querySelector('time')).toBeNull()
      unmount()
    }
  })

  it('says unknown with a dash when the value is not known rather than absent', () => {
    const { container } = render(<Age seconds={null} unknown now={NOW} />)
    expect(container.textContent).toBe('\u2014')
  })

  it('keeps a prefix inside the element as one phrase', () => {
    const at = new Date(2026, 10, 15, 11, 59, 0).getTime() / 1000
    const { container } = render(<Age seconds={at} now={NOW} prefix="Updated " />)
    expect(container.querySelector('time')?.textContent).toBe('Updated 1 min ago')
  })
})
