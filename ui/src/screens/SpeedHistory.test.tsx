import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { SpeedTestCollection, SpeedTestJob } from '../lib/api'
import { SpeedHistory } from './SpeedHistory'

const apiMocks = vi.hoisted(() => ({ speedTests: vi.fn() }))
vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})

const day = 86_400_000
const now = Date.UTC(2026, 10, 21, 12)

function job(id: string, daysAgo: number, overrides: Partial<SpeedTestJob> = {}): SpeedTestJob {
  return {
    id, plan_id: 'plan', state: 'completed', phase: 'complete', progress_percent: 100,
    provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'https://speed.cloudflare.com',
    estimated_bytes: 15_000_000, created_at: now - daysAgo * day, finished_at: now - daysAgo * day + 30_000,
    download_mbps: 400, upload_mbps: 40, idle_latency_ms: 12, idle_jitter_ms: 1, loaded_latency_ms: null, loaded_jitter_ms: null,
    bytes_downloaded: 0, bytes_uploaded: 0, contracted_download_mbps: null, contracted_upload_mbps: null,
    ...overrides,
  }
}

function collection(jobs: SpeedTestJob[], plan: Partial<SpeedTestCollection['contracted_plan']> = {}): SpeedTestCollection {
  return {
    jobs, active: null, limits: { max_history: 500 },
    test: { plan_id: 'plan', provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: '',
      download_endpoint: '', upload_endpoint: '', estimated_bytes: 0, max_duration_seconds: 30 },
    disclosure: { vantage_point: 'controller-host', router_management_calls: false, router_changes: false, saturation_warning: '', privacy: '' },
    contracted_plan: { download_mbps: 1000, upload_mbps: 100, updated_at: now, updated_by: 'owner', ...plan },
    below_plan_evidence: { usable: false, job_id: null, reason: '' },
  }
}

describe('SpeedHistory', () => {
  beforeEach(() => vi.clearAllMocks())

  it('compares each test with the plan in force when it ran, not the plan now, beside its vantage point', async () => {
    // The plan is 1000 down now; the older test ran under 500, the newer under 1000.
    apiMocks.speedTests.mockResolvedValue(collection([
      job('new', 1, { contracted_download_mbps: 1000, contracted_upload_mbps: 100 }),
      job('old', 10, { download_mbps: 600, contracted_download_mbps: 500, contracted_upload_mbps: null }),
    ]))
    render(<SpeedHistory revision={0} />)

    const table = await screen.findByRole('table')
    expect(apiMocks.speedTests).toHaveBeenCalledWith(500)
    const [, newer, older] = within(table).getAllByRole('row')
    expect(newer.textContent).toContain('40% of the 1\u00a0Gbps plan')
    expect(older.textContent).toContain('120% of the 500\u00a0Mbps plan')
    // A direction with no plan in force is said so, never compared with today's plan.
    expect(within(older).getByText('No plan set at test time')).toBeTruthy()
    for (const row of [newer, older]) expect(row.textContent).toContain('Measured from the controller host')
    expect(screen.getByRole('img', { name: /^Download from 2 tests.*1 of them below the plan in force.*Measured from the controller host\.$/ })).toBeTruthy()
  })

  it('lists a failed attempt without charting it or comparing even what it measured with the plan', async () => {
    // The download finished before the upload failed: the partial figure is shown, never compared.
    apiMocks.speedTests.mockResolvedValue(collection([
      job('failed', 1, { state: 'failed', phase: 'failed', download_mbps: 900, upload_mbps: null, idle_latency_ms: null,
        error: 'upload failed', contracted_download_mbps: 1000, contracted_upload_mbps: 100 }),
      job('done', 2, { contracted_download_mbps: 1000, contracted_upload_mbps: 100 }),
    ]))
    render(<SpeedHistory revision={0} />)

    await screen.findByRole('table')
    expect(screen.getByRole('img', { name: /^Download from 1 test against / })).toBeTruthy()
    expect(screen.getByText('1 failed or cancelled attempt is listed below and not charted.')).toBeTruthy()
    const failed = screen.getAllByRole('row').find((row) => row.textContent?.includes('upload failed'))!
    expect(failed.textContent).toContain('900\u00a0Mbps')
    expect(within(failed).getByText('Not compared: the test did not complete')).toBeTruthy()
    expect(failed.textContent).not.toContain('% of the')
  })

  it('with no plan now, compares nothing new and keeps the comparison of tests that ran under one', async () => {
    apiMocks.speedTests.mockResolvedValue(collection([
      job('only', 1),
      job('planned', 5, { download_mbps: 300, contracted_download_mbps: 500 }),
    ], { download_mbps: null, upload_mbps: null, updated_at: 0 }))
    render(<SpeedHistory revision={0} />)

    expect(await screen.findByText(/No current plan is set.*Earlier tests keep the comparison/)).toBeTruthy()
    const [, newer, older] = within(screen.getByRole('table')).getAllByRole('row')
    expect(newer.textContent).not.toContain('% of the')
    expect(older.textContent).toContain('60% of the 500\u00a0Mbps plan')
  })

  it('charts one provider and server at a time, the newest by default, and never draws two sources as one series', async () => {
    const libre = { provider: 'LibreSpeed', endpoint: 'https://speed.example.net/lt/' }
    apiMocks.speedTests.mockResolvedValue(collection([
      job('libre-new', 1, { ...libre, download_mbps: 900, contracted_download_mbps: 1000 }),
      job('cf', 2, { contracted_download_mbps: 1000 }),
      job('libre-old', 3, { ...libre, download_mbps: 850 }),
      // Another installation on the same server is another source.
      job('libre-other', 4, { provider: 'LibreSpeed', endpoint: 'https://speed.example.net/lab/', download_mbps: 100 }),
      // A provider this controller does not know (a restored row) is never read against the plan.
      job('restored', 5, { provider: 'Restored', endpoint: 'https://restored.example/', download_mbps: 100, contracted_download_mbps: 1000 }),
    ]))
    render(<SpeedHistory revision={0} />)

    const picker = await screen.findByRole('group', { name: 'Charted source' })
    const choices = within(picker).getAllByRole('radio')
    expect(choices.map((radio) => radio.closest('label')?.textContent)).toEqual([
      'LibreSpeed · speed.example.net/lt/ · 2 completed tests', 'Cloudflare · speed.cloudflare.com · 1 completed test',
      'LibreSpeed · speed.example.net/lab/ · 1 completed test', 'Restored · restored.example/ · 1 completed test'])
    expect((choices[0] as HTMLInputElement).checked).toBe(true)
    expect(screen.getByRole('img', { name: /^Download from 2 tests against LibreSpeed · speed\.example\.net\/lt\/,.*Not compared with the plan/ })).toBeTruthy()

    fireEvent.click(choices[1])
    expect(screen.getByRole('img', { name: /^Download from 1 test against Cloudflare · speed\.cloudflare\.com,.*1 of them below the plan/ })).toBeTruthy()
    // Every result stays in the table, each with its source; only Cloudflare's is compared with the plan.
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1)
    expect(rows.map((row) => within(row).getByRole('rowheader').querySelector('small')?.textContent)).toEqual([
      'LibreSpeed · speed.example.net/lt/', 'Cloudflare · speed.cloudflare.com', 'LibreSpeed · speed.example.net/lt/',
      'LibreSpeed · speed.example.net/lab/', 'Restored · restored.example/'])
    expect(rows.map((row) => row.textContent?.includes('% of the'))).toEqual([false, true, false, false, false])
    expect(rows[4].textContent).toContain('Not compared with the plan: Restored is not a provider')
  })

  it('shows no source picker when every completed test has one source', async () => {
    apiMocks.speedTests.mockResolvedValue(collection([job('a', 1), job('b', 2), job('failed', 3, { state: 'failed', provider: 'LibreSpeed', endpoint: 'https://x.example/' })]))
    render(<SpeedHistory revision={0} />)
    expect(await screen.findByRole('img', { name: /^Download from 2 tests against Cloudflare/ })).toBeTruthy()
    expect(screen.queryByRole('group', { name: 'Charted source' })).toBeNull()
  })

  it('lands a history link on its heading at once, before a slow load answers, and stays there on failure', async () => {
    let fail: (reason: Error) => void = () => {}
    apiMocks.speedTests.mockReturnValue(new Promise((_, reject) => { fail = reject }))
    window.history.replaceState(null, '', '#speed-test-history')
    try {
      render(<SpeedHistory revision={0} />)
      const heading = screen.getByRole('heading', { name: 'Speed test history' })
      expect(document.activeElement).toBe(heading)
      fail(new Error('timeout'))
      expect(await screen.findByRole('button', { name: /retry/i })).toBeTruthy()
      expect(document.activeElement).toBe(heading)
    } finally {
      window.history.replaceState(null, '', '#')
    }
  })
})
