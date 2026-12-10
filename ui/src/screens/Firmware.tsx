import { useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type { SessionInfo } from '../lib/api'
import type { FirmwareInventory, FirmwareResult } from '../lib/firmware'
import { Banner, Button, Status } from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { Group } from '../components/SettingsParts'
import { useMedia } from '../lib/media'
import { Quantity } from '../components/Quantity'
import { dateTimeMs, volume } from '../lib/format'
import './Firmware.css'

type FirmwareDevice = FirmwareInventory['devices'][number]

/** One or two words for the table's State column; the sentence for the same state is in the results below it. */
const shortStateNames: Record<FirmwareResult['state'], string> = {
  available: 'Update available', current: 'Current', ahead: 'Ahead', unsupported: 'Manual review', error: 'Unavailable',
}

const stateNames: Record<FirmwareResult['state'], string> = {
  available: 'Maintenance update available', current: 'Current in this branch', ahead: 'Ahead of catalogue',
  unsupported: 'Manual review needed', error: 'Check unavailable',
}

export function officialFirmwareURL(value: string) {
  try {
    const url = new URL(value)
    return url.protocol === 'https:' && url.hostname === 'downloads.openwrt.org' && !url.username && !url.password && !url.port
      ? url.href : undefined
  } catch { return undefined }
}

export function Firmware({ session }: { session: SessionInfo }) {
  const [inventory, setInventory] = useState<FirmwareInventory | null>(null)
  const [error, setError] = useState('')
  const [results, setResults] = useState<Record<number, FirmwareResult>>({})
  const [errors, setErrors] = useState<Record<number, string>>({})
  const [checking, setChecking] = useState<number | null>(null)
  const [revision, setRevision] = useState(0)
  const generation = useRef(0)
  const canCheck = !isDemo && (session.role === 'owner' || session.role === 'admin')
  useEffect(() => {
    const current = ++generation.current
    setInventory(null); setResults({}); setErrors({}); setError(''); setChecking(null)
    api.firmware().then((value) => { if (current === generation.current) setInventory(value) })
      .catch((cause) => { if (current === generation.current) setError(cause instanceof Error ? cause.message : String(cause)) })
    return () => { generation.current++ }
  }, [revision])
  async function check(id: number) {
    const current = generation.current
    setChecking(id)
    setResults((values) => { const next = { ...values }; delete next[id]; return next })
    setErrors((values) => ({ ...values, [id]: '' }))
    try {
      const response = await api.checkFirmware(id)
      if (response.device_id !== id) throw new Error('The controller returned a result for a different device')
      if (current === generation.current) setResults((values) => ({ ...values, [id]: response.result }))
    } catch (cause) {
      if (current === generation.current) setErrors((values) => ({ ...values, [id]: cause instanceof Error ? cause.message : String(cause) }))
    } finally { if (current === generation.current) setChecking(null) }
  }
  const devices = inventory?.devices ?? []
  // The content column is 720 px only from a 1024 px window; below that it is 415-695 px, and the table gives up its two widest columns rather than scroll sideways.
  const wide = useMedia('(min-width: 1024px)')
  const NOT_CHECKED = 'Not checked'
  const allColumns: Column<FirmwareDevice>[] = [
    { key: 'device', header: 'Device', required: true, width: wide ? undefined : 120, minWidth: wide ? undefined : 120, sortBy: (d) => (d.name || '').toLowerCase(),
      render: (d) => <span className="firmware-device-name" data-device-id={d.device_id}>{d.name || `Device ${d.device_id}`}</span> },
    // Wider than the 132 px that fits "OpenWrt 24.10.1" in macOS's system font: the same text is wider in the
    // fonts a Linux desktop falls back to and was cut to an ellipsis there. Below 1024 px, Device (120) plus two of 144 still fit 415 px; from 1024 px the 4 px comes from Board.
    { key: 'state', header: 'State', kind: 'state', width: wide ? 136 : 144,
      render: (d) => {
        const result = results[d.device_id]
        if (checking === d.device_id) return 'Checking…'
        if (errors[d.device_id]) return 'Check failed'
        return result ? (shortStateNames[result.state] ?? 'Unrecognized') : NOT_CHECKED
      } },
    { key: 'installed', header: 'Installed', width: wide ? 140 : 144, render: (d) => d.identity.release || 'Not reported' },
    // "Latest", not "Latest available": the longer heading was wider than its 104 px column and, in wider fonts,
    // pushed the table 3 px past the 720 px content column at a 1024 px window.
    { key: 'latest', header: 'Latest', width: 104, render: (d) => results[d.device_id]?.latest_version || NOT_CHECKED },
    { key: 'board', header: 'Board', priority: 2, width: 148, render: (d) => d.identity.board_name || 'Not established' },
    { key: 'target', header: 'Target', priority: 3, width: 150, render: (d) => d.identity.target || 'Not established' },
  ]
  const columns = allColumns.filter((c) => wide || !['latest', 'board', 'target'].includes(c.key))
  const latestCell = { header: 'Latest available', render: (d: FirmwareDevice) => results[d.device_id]?.latest_version || NOT_CHECKED }
    return <div className="firmware-page settings-sections">
    {error && <div role="alert"><Banner tone="critical">Firmware inventory unavailable: {error}</Banner></div>}
    <Group
      title={inventory ? `Installed firmware · ${devices.length}` : 'Installed firmware'}
      anchor="firmware-inventory"
      description={inventory ? <>
        {inventory.checking.note} Catalogue checks only. <strong className="firmware-boundary">No automatic upgrades</strong>
      </> : undefined}
      actions={<Button disabled={checking != null} onClick={() => setRevision((value) => value + 1)}>Refresh inventory</Button>}
    >
      {!inventory && !error && <div role="status" className="settings-loading">Loading stored firmware identity…</div>}
      {inventory && <>
        {!canCheck && <p className="settings-readonly">{isDemo ? 'This demo does not contact OpenWrt or a router.' : 'An Admin or Owner can run catalogue checks. You can review stored device identity.'}</p>}
        {devices.length === 0 ? <p className="settings-note">No adopted devices yet. Adopt a device to include its stored board and firmware identity here.</p> : <DataGrid
          tableLabel="Installed firmware"
          noun="devices"
          rows={devices}
          rowKey={(d) => String(d.device_id)}
          columns={columns}
          list={{ state: 'state', facts: ['installed', latestCell] }}
          empty="No adopted devices yet."
        />}
        <p className="settings-note">Identity from the stored capability probe. Re-probe in Devices after a firmware change.</p>
      </>}
    </Group>
    {inventory && <>

      {devices.length > 0 && <Group title="Device details and catalogue checks" anchor="firmware-results"
        description={canCheck ? 'Each check asks the official OpenWrt download service about one device, when you press its button.' : undefined}>
        {devices.map((device) => {
          const result = results[device.device_id]
          return <section className="firmware-result" key={device.device_id} aria-label={`Firmware result for ${device.name}`}>
            <div className="firmware-result-head">
              <div className="firmware-result-subject">
                <h3 className="firmware-result-title">{device.name || `Device ${device.device_id}`} <Status value={device.status} /></h3>
                <span className="firmware-result-identity">{[
                  device.management_mode === 'monitor_only' ? 'Monitor only' : device.management_mode === 'managed' ? 'Managed' : device.management_mode,
                  `Board ${device.identity.board_name || 'not established'}`,
                  `Target ${device.identity.target || 'not established'}`,
                  `Filesystem ${device.identity.rootfs_type || 'not established'}`,
                ].join(' · ')}</span>
              </div>
              {canCheck && (() => {
                const text = checking === device.device_id ? 'Checking catalogue…' : 'Check OpenWrt catalogue'
                return <Button aria-label={`${text} for ${device.name || `device ${device.device_id}`}`} onClick={() => void check(device.device_id)} disabled={checking != null}>{text}</Button>
              })()}
            </div>
            {errors[device.device_id] && <p role="alert" className="firmware-error">Check failed: {errors[device.device_id]}. No current result is available.</p>}
            {result && <>
              <strong>{stateNames[result.state] ?? 'Unrecognized catalogue response'}</strong>
              {result.latest_version && <p>Latest listed in branch: <b>{result.latest_version}</b></p>}
              <p>{result.message}</p><small>Checked {dateTimeMs(result.checked_at)}</small>
              {result.image && <details className="settings-disclosure"><summary>Image metadata and limitations</summary>
                <div className="settings-disclosure-body">
                  <p className="firmware-image-name">{result.image.name}</p>
                  <dl className="firmware-image-facts"><dt>Size</dt><dd><Quantity text={volume(result.image.size)} /></dd><dt>SHA-256</dt><dd><code>{result.image.sha256}</code></dd></dl>
                  <p>This is published catalogue metadata, not verification of downloaded bytes or permission to flash.</p>
                  {officialFirmwareURL(result.image.url) && <a href={officialFirmwareURL(result.image.url)} target="_blank" rel="noopener noreferrer">Open official image link ↗</a>}
                  <ul>{(result.limitations ?? []).map((item) => <li key={item}>{item}</li>)}</ul>
                </div>
              </details>}
            </>}
          </section>
        })}
      </Group>}

      <Group title="Before any firmware installation" anchor="firmware-installation">
        <p className="settings-text">Firmware flashing replaces the operating system. The controller&apos;s UCI rollback timer cannot undo a firmware flash. Installation is not enabled in this build; these checks remain required.</p>
        <ol className="firmware-checklist">{inventory.installation.required_checks.map((check) => <li key={check}>{check}</li>)}</ol>
      </Group>

      <Group title="Optional router helper" anchor="firmware-helper">
        <p className="settings-note">{inventory.agent.note}</p>
        <p className="settings-note">Source package: <code>{inventory.agent.package_path}</code></p>
        <p className="settings-note">The helper is opt-in and read-only. It does not provide a firmware execution service. Normal agent-free adoption remains available.</p>
      </Group>
    </>}
  </div>
}
