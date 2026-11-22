import { render, screen, within } from '@testing-library/react'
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
    provider: 'Cloudflare', method: 'single stream', provenance: 'controller-host', endpoint: 'speed.cloudflare.com',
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
    expect(screen.getByRole('img', { name: /^Download from 1 test,/ })).toBeTruthy()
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
