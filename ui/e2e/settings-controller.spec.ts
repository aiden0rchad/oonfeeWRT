import { expect, test, type Page } from '@playwright/test'

/**
 * Phase 3e round 3 (D): the two job histories and the Firmware table, at every width from 720 to 1023 px, where the
 * sidebar is showing and the Settings content is only 415-695 px wide. No sideways scroll, Download always whole and
 * inside the window, State and Installed never truncated, the failure reason complete. Every response is from this
 * file; nothing reaches a controller or a router.
 */

const fixtures = {
 "diagnostics": {
  "controller_log": {
   "available": true,
   "gaps": [
    "controller log backup-3 segment is unavailable",
    "controller log backup-2 segment is unavailable",
    "controller log backup-1 segment is unavailable"
   ]
  },
  "excluded_secret_classes": [
   "controller passphrases",
   "password hashes",
   "session and CSRF tokens",
   "router credentials",
   "Wi-Fi keys",
   "private keys and certificates",
   "raw database and keyring",
   "client notes and fixed-address assignments"
  ],
  "jobs": [],
  "limits": {
   "archive_bytes": 17825792,
   "collection_timeout_seconds": 10,
   "controller_log_input_bytes": 8388608,
   "controller_log_output_bytes": 2097152,
   "devices": 256,
   "events": 1000,
   "history": 20,
   "retention_seconds": 900,
   "sources": 1024
  },
  "mode": "stored",
  "router_changes": false,
  "router_management_calls": false,
  "sections": [
   {
    "id": "controller",
    "label": "Controller",
    "description": "Version, schema, platform, uptime, health and integrity state."
   },
   {
    "id": "devices",
    "label": "Devices",
    "description": "Stored router model, target, firmware, kernel and capability evidence."
   },
   {
    "id": "coverage",
    "label": "Coverage",
    "description": "Stored topology, radio and collection-source state."
   },
   {
    "id": "events",
    "label": "Events",
    "description": "Bounded general and security-audit event summaries."
   },
   {
    "id": "logs",
    "label": "Controller logs",
    "description": "A bounded, redacted tail of retained controller JSON logs."
   }
  ]
 },
 "backups": {
  "descriptor": {
   "plan_id": "controller-backup-export-v1",
   "format": "oonfeewrt-portable-backup",
   "format_version": 1,
   "file_extension": ".oowrtbak",
   "snapshot": "Online, transactionally consistent SQLite snapshot.",
   "encryption": "XChaCha20-Poly1305 artifact; the controller data key is wrapped by an Argon2id key derived from the separate export passphrase.",
   "includes": [
    "Controller database: accounts and password hashes, settings, desired network and WLAN configuration, inventory, telemetry and events.",
    "Saved device and Wi-Fi credentials in their controller-encrypted database form.",
    "Portable controller data key wrapped by the separate export passphrase."
   ],
   "excludes": [
    "Controller runtime passphrase, active browser sessions and CSRF tokens.",
    "Router firmware, packages, files, live router reads and controller log files.",
    "Other backup and diagnostic artifacts."
   ]
  },
  "disclosure": {
   "router_management_calls": false,
   "router_changes": false,
   "automatic_router_apply": false,
   "separate_export_passphrase": true,
   "export_passphrase_recoverable": false,
   "summary": "Anyone with this file and its export passphrase can recover the included controller state and saved credentials. The controller cannot recover a lost export passphrase."
  },
  "limits": {
   "history": 5,
   "retention_seconds": 900,
   "export_timeout_seconds": 1800,
   "max_database_bytes": 1073741824,
   "max_artifact_bytes": 1090519040,
   "min_export_passphrase_characters": 16,
   "max_export_passphrase_bytes": 4096
  },
  "jobs": []
 },
 "restores": {
  "descriptor": {
   "format": "oonfeewrt-portable-backup",
   "format_version": 1,
   "upload_content_type": "application/vnd.oonfeewrt.backup",
   "confirmation_contract": "controller-restore-confirm-v1",
   "typed_confirmation": "RESTORE CONTROLLER",
   "confirmation_requires": [
    "Re-enter the export passphrase.",
    "Enter the current destination controller runtime passphrase.",
    "Acknowledge controller restart and active-session revocation.",
    "Acknowledge that router writes stay suppressed after restore until an owner resumes them.",
    "Acknowledge that restored desired configuration is never applied to routers automatically."
   ]
  },
  "disclosure": {
   "router_management_calls": false,
   "router_changes": false,
   "live_controller_changes": false,
   "automatic_router_apply": false,
   "summary": "Upload and preview authenticate, migrate and validate only disposable controller state. They do not change this controller or contact routers."
  },
  "limits": {
   "max_upload_bytes": 1090519040,
   "max_database_bytes": 1073741824,
   "history": 5,
   "retention_seconds": 1800,
   "preview_timeout_seconds": 1800,
   "confirmation_timeout_seconds": 1800,
   "min_export_passphrase_characters": 16,
   "max_export_passphrase_bytes": 4096
  },
  "uploads": [],
  "previews": []
 },
 "suppression": {
  "suppression": {
   "active": false
  }
 }
} as Record<string, any>
const now = Date.now()
const jobs = {
  diagnostics: [
    { id: 'd'.repeat(43), state: 'completed', phase: 'Bundle ready to download.', progress_percent: 100, created_at: now - 120_000, started_at: now - 119_000, finished_at: now - 100_000, expires_at: now + 3_600_000, size_bytes: 4096 },
    { id: 'e'.repeat(43), state: 'failed', phase: 'Collection stopped', progress_percent: 40, created_at: now - 90_000, started_at: now - 89_000, finished_at: now - 60_000, expires_at: now + 3_600_000, error: 'collector timed out after 30 seconds while reading stored device evidence from every adopted router' },
  ],
  backups: [
    { id: 'b'.repeat(43), state: 'completed', phase: 'Encrypted backup ready to download.', progress_percent: 100, created_at: now - 120_000, started_at: now - 119_000, finished_at: now - 100_000, expires_at: now + 3_600_000, size_bytes: 340_000, sha256: 'a'.repeat(64), schema_version: 25, controller_version: 'dev' },
    { id: 'c'.repeat(43), state: 'failed', phase: 'Snapshot failed', progress_percent: 20, created_at: now - 90_000, started_at: now - 89_000, finished_at: now - 60_000, expires_at: now + 3_600_000, error: 'the controller snapshot could not be written: no space left on device for the temporary database copy' },
  ],
}
const device = (id: number, name: string, board = 'glinet,gl-mt6000') => ({ device_id: id, name, status: 'online', management_mode: 'managed', identity_source: 'stored_capability_probe',
  identity: { board_name: board, target: 'mediatek/filogic', rootfs_type: 'squashfs', release: 'OpenWrt 24.10.1' } })
const firmware = {
  devices: [device(1, 'Studio gateway'), device(2, 'Workspace access point with a long name', 'tplink,archer-c7-v2')],
  checking: { source_url: 'https://downloads.openwrt.org/', scope: 'same-branch', note: 'Checks run only when requested.' },
  agent: { available: true, installed_state: 'unknown', package_path: 'deploy/openwrt-agent', note: 'No helper is installed automatically.' },
  installation: { enabled: false, required_checks: ['Validate the exact image on the device.'] },
}

async function install(page: Page) {
  await page.addInitScript(() => {
    class FixtureWebSocket {
      static readonly OPEN = 1
      readyState = 0
      onopen: ((event: Event) => void) | null = null
      onclose: ((event: Event) => void) | null = null
      constructor() { queueMicrotask(() => { this.readyState = 1; this.onopen?.(new Event('open')) }) }
      send() {}
      close() { this.readyState = 3; this.onclose?.(new Event('close')) }
    }
    Object.defineProperty(window, 'WebSocket', { value: FixtureWebSocket })
  })
  await page.route('**/api/**', async (route) => {
    const path = new URL(route.request().url()).pathname.replace('/api/v1', '')
    const json = (body: unknown) => route.fulfill({ json: body })
    switch (path) {
      case '/setup': return json({ needs_setup: false })
      case '/session': return json({ admin_id: 1, username: 'owner', role: 'owner', role_label: 'Owner', csrf: 'fixture', reauthenticated_until: null })
      case '/devices': return json({ devices: [] })
      case '/devices/trends': return json({ from: 0, to: 0, bucket_ms: 300000, resolution: '5m', devices: [] })
      case '/updates': return json({ state: 'unknown', current_version: 'dev', update_available: false, message: 'Development build.' })
      case '/firmware': return json(firmware)
      case '/diagnostics': return json({ ...fixtures.diagnostics, jobs: jobs.diagnostics })
      case '/backups': return json({ ...fixtures.backups, jobs: jobs.backups })
      case '/restores': return json(fixtures.restores)
      case '/restores/suppression': return json(fixtures.suppression)
      case '/dashboard': return json({ focused_devices: 0, series_count: 0 })
      default: return route.fulfill({ status: 500, json: { error: `unmocked fixture route: ${path}` } })
    }
  })
}

const widths = [720, 760, 800, 840, 880, 920, 960, 1000, 1023, 1024, 1280, 1440]

for (const width of widths) {
  test(`${width}px: histories and Firmware fit without sideways scroll, Download whole, reasons complete`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await install(page)
    for (const [section, reason] of [
      ['diagnostics', 'Collection stopped \u00b7 collector timed out after 30 seconds while reading stored device evidence from every adopted router'],
      ['backups', 'Snapshot failed \u00b7 the controller snapshot could not be written: no space left on device for the temporary database copy'],
      ['firmware', ''],
    ]) {
      await page.goto(`/settings?section=${section}`)
      if (section === 'firmware') await expect(page.getByRole('table', { name: 'Installed firmware' })).toBeVisible()
      else await expect(page.getByText(reason, { exact: true })).toBeVisible()
      const m = await page.evaluate(() => {
        const main = document.querySelector('#main-content')!
        const root = document.documentElement
        const scrollers = [...main.querySelectorAll<HTMLElement>('.dg-scroll')].filter((e) => e.scrollWidth - e.clientWidth > 1).map((e) => e.scrollWidth - e.clientWidth)
        const downloads = [...main.querySelectorAll<HTMLElement>('button')].filter((b) => /^Download/.test(b.textContent ?? '')).map((b) => {
          const r = b.getBoundingClientRect()
          const box = b.closest('.dg-scroll')!.getBoundingClientRect()
          return r.left >= box.left - 0.5 && r.right <= box.right + 0.5 && r.right <= innerWidth && b.scrollWidth <= b.clientWidth + 1
        })
        const clipped = [...main.querySelectorAll<HTMLElement>('td[data-col="state"], td[data-col="installed"]')].filter((td) => {
          const cell = td.firstElementChild as HTMLElement | null
          return cell != null && cell.scrollWidth - cell.clientWidth > 1
        }).length
        return { page: root.scrollWidth - root.clientWidth, scrollers, downloads, clipped }
      })
      expect(m.page, `${section} page overflow`).toBe(0)
      expect(m.scrollers, `${section} table scrolls sideways`).toEqual([])
      expect(m.clipped, `${section} State/Installed truncated`).toBe(0)
      if (section === 'firmware' && width >= 1024) {
        await expect(page.getByRole('table', { name: 'Installed firmware' }).getByText('glinet,gl-mt6000').first()).toBeVisible()
        const board = await page.evaluate(() => [...document.querySelectorAll<HTMLElement>('td[data-col="board"] > *')].filter((c) => c.scrollWidth - c.clientWidth > 1).length)
        expect(board, 'Board truncated').toBe(0)
      }
      if (section !== 'firmware') {
        expect(m.downloads.length).toBe(1)
        expect(m.downloads.every(Boolean), `${section} Download clipped`).toBe(true)
      }
    }
  })
}

// Enlarged text: every computed size doubled, as a browser's text-only zoom does to px tokens. Download must stay whole.
for (const width of [720, 1024, 1440]) {
  test(`${width}px with text at 200%: Download buttons are whole in both histories`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await install(page)
    for (const section of ['diagnostics', 'backups']) {
      await page.goto(`/settings?section=${section}`)
      await expect(page.getByRole('button', { name: /^Download/ })).toBeVisible()
      await page.evaluate(() => {
        const elements = [...document.querySelectorAll<HTMLElement>('body, body *')]
        const sizes = elements.map((element) => parseFloat(getComputedStyle(element).fontSize))
        elements.forEach((element, index) => { element.style.fontSize = `${sizes[index] * 2}px` })
      })
      const whole = await page.evaluate(() => {
        const b = [...document.querySelectorAll<HTMLElement>('#main-content button')].find((x) => /^Download/.test(x.textContent ?? ''))!
        const r = b.getBoundingClientRect()
        const cell = b.closest('td')!.getBoundingClientRect()
        const scroller = b.closest('.dg-scroll')!
        return { text: b.scrollWidth <= b.clientWidth + 1 && b.scrollHeight <= b.clientHeight + 1, inCell: r.left >= cell.left - 0.5 && r.right <= cell.right + 0.5, noScroll: scroller.scrollWidth - scroller.clientWidth <= 1 }
      })
      expect(whole, `${section} Download at 200% text`).toEqual({ text: true, inCell: true, noScroll: true })
    }
  })
}
