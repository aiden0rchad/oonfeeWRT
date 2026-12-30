import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { Client } from '../lib/api'
import { ClientPolicyForm } from './ClientPolicyForm'

const mocks = vi.hoisted(() => ({ saveClientPolicy: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))
const client = { mac: 'aa:bb:cc:dd:ee:ff', blocked: false, fixed_ip: '', group: '' } as Client
const onSaved = vi.fn()
const form = (record = client) => <ClientPolicyForm client={record} onSaved={onSaved} onCancel={() => {}} />

beforeEach(() => {
  vi.clearAllMocks()
  mocks.saveClientPolicy.mockResolvedValue({ client })
})

it('disables Save without edits and refuses an empty form submission', () => {
  const { container } = render(form())
  const save = screen.getByRole('button', { name: 'Save client policy' }) as HTMLButtonElement
  expect(save.disabled).toBe(true)
  fireEvent.click(save)
  fireEvent.submit(container.querySelector('form')!)
  expect(mocks.saveClientPolicy).not.toHaveBeenCalled()
  expect(onSaved).not.toHaveBeenCalled()
})

it('updates untouched policy fields when a fresh client record arrives', () => {
  const { rerender } = render(form())
  rerender(form({ ...client, blocked: true, fixed_ip: '192.168.20.50', group: 'work' }))
  expect((screen.getByRole('checkbox') as HTMLInputElement).checked).toBe(true)
  expect((screen.getByLabelText('Fixed IPv4 (blank clears)') as HTMLInputElement).value).toBe('192.168.20.50')
  expect((screen.getByLabelText('Client group (blank clears)') as HTMLInputElement).value).toBe('work')
})

it('preserves an edited group across refreshes and saves only the fields edited', async () => {
  const { rerender } = render(form())
  fireEvent.change(screen.getByLabelText('Client group (blank clears)'), { target: { value: ' office ' } })
  rerender(form({ ...client, blocked: true, fixed_ip: '192.168.20.50', group: 'remote' }))
  expect((screen.getByLabelText('Client group (blank clears)') as HTMLInputElement).value).toBe(' office ')
  fireEvent.click(screen.getByRole('button', { name: 'Save client policy' }))
  await waitFor(() => expect(mocks.saveClientPolicy).toHaveBeenCalledWith(client.mac, { group: 'office' }))
})

it('sends intentional unblocking and clearing without overwriting an untouched group', async () => {
  render(form({ ...client, blocked: true, fixed_ip: '192.168.20.50', group: 'work' }))
  fireEvent.click(screen.getByRole('checkbox'))
  fireEvent.change(screen.getByLabelText('Fixed IPv4 (blank clears)'), { target: { value: ' ' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save client policy' }))
  await waitFor(() => expect(mocks.saveClientPolicy).toHaveBeenCalledWith(client.mac, { blocked: false, fixed_ip: '' }))
})
