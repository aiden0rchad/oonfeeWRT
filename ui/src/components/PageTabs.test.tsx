import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { PageTabs } from './PageTabs'
import type { PageTab } from './PageTabs'

const tabs: PageTab[] = [
  { id: 'statistics', label: 'Statistics', href: '/insights/statistics' },
  { id: 'reports', label: 'Reports', href: '/insights/reports' },
  { id: 'alerts', label: 'Alerts', href: '/insights/alerts' },
  { id: 'logs', label: 'Logs', href: '/insights/logs' },
]

function Host({ initial = 'statistics', onSelect }: { initial?: string; onSelect?: (id: string) => void }) {
  const [current, setCurrent] = useState(initial)
  return <PageTabs label="Insights sections" tabs={tabs} current={current} idPrefix="insights"
    onSelect={(id) => { onSelect?.(id); setCurrent(id) }} />
}
const tab = (name: string) => screen.getByRole('tab', { name })

describe('PageTabs', () => {
  it('is a named tablist of links with their ids, hrefs, selection and one tab stop', () => {
    render(<Host initial="reports" />)
    expect(screen.getByRole('tablist', { name: 'Insights sections' })).toBeTruthy()
    expect(screen.getAllByRole('tab').map((node) => node.textContent)).toEqual(['Statistics', 'Reports', 'Alerts', 'Logs'])
    for (const item of tabs) {
      const node = tab(item.label)
      expect(node.tagName).toBe('A')
      expect(node.getAttribute('href')).toBe(item.href)
      expect(node.id).toBe(`insights-tab-${item.id}`)
      expect(node.getAttribute('aria-controls')).toBe('insights-panel')
    }
    expect(screen.getAllByRole('tab').map((node) => node.getAttribute('aria-selected'))).toEqual(['false', 'true', 'false', 'false'])
    expect(screen.getAllByRole('tab').map((node) => node.getAttribute('tabindex'))).toEqual(['-1', '0', '-1', '-1'])
  })

  it('selects on a plain click and keeps the browser from following the link', () => {
    const onSelect = vi.fn()
    render(<Host onSelect={onSelect} />)
    expect(fireEvent.click(tab('Alerts'))).toBe(false)
    expect(onSelect).toHaveBeenCalledExactlyOnceWith('alerts')
    expect(tab('Alerts').getAttribute('aria-selected')).toBe('true')
    expect(tab('Alerts').getAttribute('tabindex')).toBe('0')
    expect(tab('Statistics').getAttribute('tabindex')).toBe('-1')
  })

  it('leaves a modified or middle click to the browser', () => {
    const onSelect = vi.fn()
    render(<Host onSelect={onSelect} />)
    for (const init of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
      expect(fireEvent.click(tab('Logs'), init)).toBe(true)
    }
    expect(onSelect).not.toHaveBeenCalled()
    expect(tab('Statistics').getAttribute('aria-selected')).toBe('true')
  })

  it('moves with Right and Left, wrapping at both ends, and focuses the new tab', async () => {
    const onSelect = vi.fn()
    render(<Host initial="logs" onSelect={onSelect} />)
    tab('Logs').focus()
    expect(fireEvent.keyDown(tab('Logs'), { key: 'ArrowRight' })).toBe(false)
    expect(onSelect).toHaveBeenLastCalledWith('statistics')
    await waitFor(() => expect(document.activeElement).toBe(tab('Statistics')))
    fireEvent.keyDown(tab('Statistics'), { key: 'ArrowLeft' })
    expect(onSelect).toHaveBeenLastCalledWith('logs')
    await waitFor(() => expect(document.activeElement).toBe(tab('Logs')))
    fireEvent.keyDown(tab('Logs'), { key: 'ArrowLeft' })
    expect(onSelect).toHaveBeenLastCalledWith('alerts')
    await waitFor(() => expect(document.activeElement).toBe(tab('Alerts')))
  })

  it('jumps to the first and last tab with Home and End', async () => {
    const onSelect = vi.fn()
    render(<Host initial="reports" onSelect={onSelect} />)
    tab('Reports').focus()
    expect(fireEvent.keyDown(tab('Reports'), { key: 'End' })).toBe(false)
    expect(onSelect).toHaveBeenLastCalledWith('logs')
    await waitFor(() => expect(document.activeElement).toBe(tab('Logs')))
    fireEvent.keyDown(tab('Logs'), { key: 'Home' })
    expect(onSelect).toHaveBeenLastCalledWith('statistics')
    await waitFor(() => expect(document.activeElement).toBe(tab('Statistics')))
    expect(tab('Statistics').getAttribute('aria-selected')).toBe('true')
  })

  it('ignores other keys', () => {
    const onSelect = vi.fn()
    render(<Host onSelect={onSelect} />)
    expect(fireEvent.keyDown(tab('Statistics'), { key: 'ArrowDown' })).toBe(true)
    expect(fireEvent.keyDown(tab('Statistics'), { key: 'a' })).toBe(true)
    expect(onSelect).not.toHaveBeenCalled()
  })
})
