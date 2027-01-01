import { useEffect, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import type { SessionInfo } from '../lib/api'
import type { SNMPPort, SNMPTarget, SNMPTargets } from '../lib/snmp'
import { isDemo } from '../lib/mode'
import { Banner, Button, Field } from '../components/ui'
import { Disclosure, Group, Row } from '../components/SettingsParts'
import { UNKNOWN, dateTimeMs, decimal, duration, linkSpeed, percent, rate, volume } from '../lib/format'
import './SNMPDevices.css'

const REFRESH_MS = 30_000
const message = (cause: unknown) => (cause instanceof Error ? cause.message : String(cause))
const stateText = (target: SNMPTarget) => !target.readable ? 'Settings unreadable' : target.state === 'off' ? 'Off'
  : target.state === 'waiting' ? 'Waiting for the first reading' : target.state === 'failing' ? 'Not answering' : 'Answering'

/** Link state in words: a port the device's owner turned off is not the same as one with nothing plugged in. */
export function portLink(port: SNMPPort): string {
  if (port.admin === 'down') return 'Turned off'
  if (port.oper === 'up') return 'Up'
  return port.oper === 'unknown' ? 'Unknown' : port.oper === 'not_present' ? 'Not present' : 'Down'
}
export function portPoE(port: SNMPPort): string {
  if (!port.poe) return UNKNOWN
  if (port.poe.enabled === false) return 'Off'
  switch (port.poe.state) {
    case 'delivering': return port.poe.class == null ? 'Powering' : `Powering, class ${port.poe.class}`
    case 'searching': return 'No powered device'
    case 'fault': case 'other_fault': return 'Fault'
    case 'disabled': return 'Off'
    default: return 'Unknown'
  }
}

function Ports({ target, ports }: { target: SNMPTarget; ports: SNMPPort[] }) {
  const [all, setAll] = useState(false)
  const physical = ports.filter((port) => port.physical)
  const other = ports.length - physical.length
  const shown = all || physical.length === 0 ? ports : physical
  const poe = ports.some((port) => port.poe)
  return <>
    <div className="snmp-ports" role="region" aria-label={`Ports of ${target.name}`} tabIndex={0}>
      <table>
        <thead><tr>
          <th scope="col">Port</th><th scope="col">Link</th><th scope="col">Speed</th><th scope="col">In</th><th scope="col">Out</th>
          <th scope="col">Errors in / out</th>{poe && <th scope="col">PoE</th>}
        </tr></thead>
        <tbody>{shown.map((port) => <tr key={port.index}>
          <th scope="row">{port.name}{port.alias && <span className="snmp-alias">{port.alias}</span>}</th>
          <td>{portLink(port)}</td>
          <td>{port.speed_mbps == null ? UNKNOWN : `${linkSpeed(port.speed_mbps)}${port.duplex ? ` ${port.duplex}` : ''}`}</td>
          <td>{rate(port.rx_bps)}</td><td>{rate(port.tx_bps)}</td>
          <td>{decimal(port.rx_errors)} / {decimal(port.tx_errors)}</td>
          {poe && <td>{portPoE(port)}</td>}
        </tr>)}</tbody>
      </table>
    </div>
    {physical.length > 0 && other > 0 && <div className="settings-actions">
      <Button onClick={() => setAll(!all)}>{all ? 'Show only Ethernet ports' : `Show ${other} other interface${other === 1 ? '' : 's'}`}</Button>
    </div>}
  </>
}

function Reading({ target }: { target: SNMPTarget }) {
  const reading = target.reading
  if (!reading) return null
  const memory = reading.memory_total_bytes == null ? null : `${volume(reading.memory_used_bytes)} of ${volume(reading.memory_total_bytes)}`
  return <>
    <div className="integration-props">
      <Row label="Device says it is">{reading.sys_descr || UNKNOWN}{reading.sys_name && ` (${reading.sys_name})`}</Row>
      <Row label="Up for">{duration(reading.uptime_s)}</Row>
      {reading.cpu_percent != null && <Row label="Processor">{percent(reading.cpu_percent)}</Row>}
      {memory && <Row label="Memory">{memory}</Row>}
      {reading.poe_budget_w != null && <Row label="PoE power">{reading.poe_used_w == null ? 'Use unknown' : `${decimal(reading.poe_used_w)} W`} of {decimal(reading.poe_budget_w)} W</Row>}
      <Row label="Last reading">{dateTimeMs(reading.read_at)}{target.state === 'failing' && ' (old: the device is not answering now)'}</Row>
    </div>
    <Ports target={target} ports={reading.ports} />
    {reading.notes.length > 0 && <ul className="integration-notes">{reading.notes.map((note) => <li key={note}>{note}</li>)}</ul>}
  </>
}

interface Form { target: SNMPTarget | null; removing: boolean; name: string; host: string; port: string; community: string; replace: boolean; enabled: boolean }

export function SNMPDevices({ session }: { session: SessionInfo }) {
  const owner = session.role === 'owner' && !isDemo
  const [data, setData] = useState<SNMPTargets | null>(null)
  const [loadError, setLoadError] = useState('')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [form, setForm] = useState<Form | null>(null)
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  // Only the newest request may change what is shown: a slow refresh must not undo a save.
  const generation = useRef(0)

  function load() {
    const current = ++generation.current
    api.snmp().then((value) => { if (current === generation.current) { setData(value); setLoadError('') } })
      .catch((cause) => { if (current === generation.current) setLoadError(message(cause)) })
  }
  useEffect(() => {
    load()
    const timer = setInterval(load, REFRESH_MS)
    return () => { clearInterval(timer); generation.current++ }
  }, [])

  function open(target: SNMPTarget | null, removing = false) {
    setForm({ target, removing, name: target?.name ?? '', host: target?.host ?? '', port: String(target?.port || 161), community: '', replace: target == null, enabled: target?.enabled ?? true })
    setPassword(''); setError(''); setNotice('')
  }
  const moved = form?.target != null && (form.host.trim().toLowerCase() !== form.target.host || Number(form.port) !== form.target.port)
  const needsCommunity = form != null && !form.removing && (form.replace || moved)

  async function submit(event: React.FormEvent) {
    event.preventDefault()
    if (!form) return
    setBusy(true); setError(''); setNotice('')
    try {
      await api.reauthenticate(password)
      const input = { name: form.name, host: form.host, port: Number(form.port), enabled: form.enabled, ...(needsCommunity ? { community: form.community } : {}) }
      const saved = !form.target ? await api.addSnmp({ ...input, community: form.community })
        : form.removing ? await api.deleteSnmp(form.target.id, form.target.revision)
        : await api.saveSnmp(form.target.id, form.target.revision, input)
      generation.current++
      setData(saved); setLoadError(''); setForm(null)
      setNotice(form.removing ? 'Removed, with everything read from it. The device itself is unchanged.'
        : form.enabled ? 'Saved. The first reading takes a few seconds; traffic rates need a second one.' : 'Saved, and not being read.')
      if (!form.removing && form.enabled) setTimeout(load, 5000)
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 409) { setForm(null); load() }
      setError(message(cause))
    } finally { setPassword(''); setBusy(false) }
  }

  return <Group title="SNMP devices" anchor="integrations-snmp"
    description="Switches and routers that do not run OpenWrt, read over SNMP: ports, speeds, traffic and PoE. They are monitored, not adopted: nothing on them is ever changed.">
    <Disclosure summary="What this reads: SNMP">
      <p>While a device is on, the controller asks it every {data?.interval_s ?? 60} seconds for its name, uptime, processor and memory use, its ports with their state, speed, traffic and error counters, and its PoE state. The readings are held in memory and are not stored. The controller sends read requests only and cannot change a setting.</p>
      <p>SNMP v2c sends the community unencrypted, so use it only on a network you trust. Give the device a read-only community that is not used for anything else, and let it accept requests from this controller only where it can.</p>
    </Disclosure>
    {loadError && <div role="alert"><Banner tone="critical">SNMP devices unavailable: {loadError}</Banner></div>}
    {!data && !loadError && <div role="status" className="settings-loading">Loading SNMP devices…</div>}
    {error && <p role="alert" className="integration-error">{error}</p>}
    {notice && <p role="status" className="settings-note">{notice}</p>}
    {data?.targets.length === 0 && <p className="settings-note">No SNMP devices are saved.</p>}
    {data?.targets.map((target) => <section className="integration-result" key={target.id} aria-label={target.name || `SNMP device ${target.id}`}>
      <h3>{target.name || `SNMP device ${target.id}`}</h3>
      <span className="snmp-monitored">Monitored over SNMP, not adopted</span>
      <p className="settings-note"><strong className="integration-state">{stateText(target)}</strong>{target.host && ` · ${target.host}${target.port === 161 ? '' : `, port ${target.port}`}`}</p>
      {!target.readable && <p className="integration-error">The saved settings could not be decrypted. Remove this device and add it again.</p>}
      {target.error && <p role="alert" className="integration-error">{target.error}</p>}
      <Reading target={target} />
      {owner && <div className="settings-actions">
        {target.readable && <Button disabled={busy || form != null} onClick={() => open(target)} aria-label={`Edit ${target.name}`}>Edit</Button>}
        <Button disabled={busy || form != null} onClick={() => open(target, true)} aria-label={`Remove ${target.name || `SNMP device ${target.id}`}`}>Remove</Button>
      </div>}
    </section>)}
    {owner && data && !form && <div className="settings-actions">
      <Button kind="primary" disabled={busy || data.targets.length >= data.max_targets} onClick={() => open(null)}>Add SNMP device</Button>
    </div>}
    {!owner && <p className="settings-readonly">{isDemo ? 'The demo never contacts an SNMP device.' : 'Only the Owner can add, change or remove SNMP devices.'}</p>}
    {form && owner && <form className="integration-form" onSubmit={(event) => void submit(event)}>
      <h3>{form.removing ? `Remove ${form.target?.name || 'this SNMP device'}?` : form.target ? `Edit ${form.target.name}` : 'Add an SNMP device'}</h3>
      {!form.removing && <fieldset disabled={busy}>
        <Field label="Device name" required maxLength={64} value={form.name} autoComplete="off" onChange={(event) => setForm({ ...form, name: event.target.value })} />
        <Field label="Address" required value={form.host} placeholder="switch.example" autoComplete="off" onChange={(event) => setForm({ ...form, host: event.target.value })} />
        <Field label="UDP port" type="number" required min={1} max={65535} value={form.port} onChange={(event) => setForm({ ...form, port: event.target.value })} />
        {form.target && !moved && <label className="integration-checkbox"><input type="checkbox" checked={form.replace} onChange={(event) => setForm({ ...form, replace: event.target.checked, community: '' })} />Replace the saved community</label>}
        {needsCommunity && <Field label="Read-only community" type="password" required value={form.community} autoComplete="new-password" onChange={(event) => setForm({ ...form, community: event.target.value })} />}
        {moved && <p className="settings-note">The saved community is not sent to a new address: enter the one for this device.</p>}
        <label className="integration-checkbox"><input type="checkbox" checked={form.enabled} onChange={(event) => setForm({ ...form, enabled: event.target.checked })} />Read this device every {data?.interval_s ?? 60} seconds</label>
      </fieldset>}
      <p className="settings-note">{form.removing ? 'This removes the saved settings and what was read. The device keeps running unchanged.' : 'The community is encrypted by the controller keyring and is never shown again. Confirm your controller identity to continue.'}</p>
      <Field label="Your controller password" type="password" required disabled={busy} value={password} autoComplete="current-password" onChange={(event) => setPassword(event.target.value)} />
      <div className="settings-actions">
        <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…' : form.removing ? 'Confirm removal' : 'Save device'}</Button>
        <Button disabled={busy} onClick={() => { setForm(null); setPassword(''); setError('') }}>Cancel</Button>
      </div>
    </form>}
  </Group>
}
