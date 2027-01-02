import { useEffect, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type { Device, SessionInfo } from '../lib/api'
import type { AdGuardConfig, AdGuardResult, WireGuardResult } from '../lib/integrations'
import { Banner, Button, Field } from '../components/ui'
import { Disclosure, Group, Row } from '../components/SettingsParts'
import { dateTimeMs, decimal, latency, volume } from '../lib/format'
import { Quantity } from '../components/Quantity'
import { MQTTPublish } from './MQTTPublish'
import { SNMPDevices } from './SNMPDevices'
import { AdGuardHistory } from './AdGuardHistory'
import './Integrations.css'

const bytes = (value: number | null) => (value == null || !Number.isFinite(value) || value < 0 ? 'Unavailable' : volume(value))
const flag = (value: boolean | null) => value === true ? 'Enabled' : value === false ? 'Disabled' : 'Unavailable'
/** Whether what is typed names the saved origin, spelled the way the controller spells it (host case, IPv6 form, port 443 and leading zeros do not matter); null while it is not an origin yet. */
export function sameOrigin(typed: string, saved: string): boolean | null {
  try { return new URL(typed.trim()).origin === new URL(saved).origin } catch { return null }
}

export function Integrations({ devices, session }: { devices: Device[]; session: SessionInfo }) {
  const owner = session.role === 'owner' && !isDemo
  const canCheck = !isDemo && (session.role === 'owner' || session.role === 'admin')
  const [config, setConfig] = useState<AdGuardConfig | null>(null)
  const [configError, setConfigError] = useState('')
  const [url, setURL] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [fingerprint, setFingerprint] = useState('')
  const [replacePassword, setReplacePassword] = useState(false)
  const [controllerPassword, setControllerPassword] = useState('')
  const [editing, setEditing] = useState(false)
  const [removing, setRemoving] = useState(false)
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<AdGuardResult | null>(null)
  const [error, setError] = useState('')
  const [checkError, setCheckError] = useState('')
  const [checkRunning, setCheckRunning] = useState(false)
  const [notice, setNotice] = useState('')
  const [revision, setRevision] = useState(0)
  /** The settings revision the failed connection read came with, for removing that connection, and only it, while it cannot be read. */
  const [fallbackRevision, setFallbackRevision] = useState<number | null>(null)
  /** The revision the open form was opened with; a change made since by anyone refuses the form. */
  const [formRevision, setFormRevision] = useState<number | null>(null)
  /** Changes when the server is replaced or removed, or changed by someone else: the history panel starts over, so no figure of the previous server stays on screen. */
  const [historyEpoch, setHistoryEpoch] = useState(0)
  const [deviceID, setDeviceID] = useState(0)
  const [wireguard, setWireguard] = useState<WireGuardResult | null>(null)
  const [wgError, setWGError] = useState('')
  const [wgBusy, setWGBusy] = useState(false)
  const generation = useRef(0)
  const wgGeneration = useRef(0)

  useEffect(() => {
    const current = ++generation.current
    setConfig(null); setConfigError(''); setResult(null); setFallbackRevision(null)
    api.adguard().then((value) => { if (current === generation.current) setConfig(value) })
      .catch((cause) => {
        if (current !== generation.current) return
        setConfigError(cause instanceof Error ? cause.message : String(cause))
        const body = cause instanceof ApiError ? cause.body as { revision?: unknown } | undefined : undefined
        if (typeof body?.revision === 'number') setFallbackRevision(body.revision)
      })
    return () => { generation.current++ }
  }, [revision])
  useEffect(() => {
    if (!devices.some((device) => device.id === deviceID)) setDeviceID(devices.find((device) => device.adopted)?.id ?? 0)
  }, [devices, deviceID])
  useEffect(() => {
    wgGeneration.current++; setWireguard(null); setWGError(''); setWGBusy(false)
    return () => { wgGeneration.current++ }
  }, [deviceID])
  function beginEdit(remove = false) {
    setURL(config?.url ?? ''); setUsername(config?.username ?? ''); setFingerprint(config?.tls_fingerprint ?? '')
    setFormRevision(config?.revision ?? fallbackRevision)
    setPassword(''); setControllerPassword(''); setReplacePassword(false); setEditing(true); setRemoving(remove); setError(''); setNotice('')
  }
  /** The history panel saved a schedule change from revision `from` to `to`. The connection shown is still the current one only if it was read at `from`; a form already open keeps its own revision. */
  function scheduleSaved(from: number, to: number) {
    if (config?.revision === from) setConfig({ ...config, revision: to })
    else setRevision((value) => value + 1)
  }
  async function save(event: React.FormEvent) {
    event.preventDefault()
    const expected = formRevision
    if (expected == null) { setError('The current settings have not loaded yet. Refresh settings and try again.'); return }
    const current = ++generation.current
    setBusy(true); setError(''); setCheckError(''); setNotice(''); setResult(null)
    try {
      await api.reauthenticate(controllerPassword)
      let replaced = removing
      if (removing) await api.deleteAdguard(expected)
      else {
        const saved = await api.saveAdguard({ url, username, tls_fingerprint: fingerprint, revision: expected,
          ...(!config?.configured || replacePassword ? { password } : {}) })
        replaced = saved.url !== config?.url
      }
      if (replaced) setHistoryEpoch((value) => value + 1)
      if (current === generation.current) {
        setEditing(false)
        setNotice(removing ? 'AdGuard connection removed. History is off and its stored hours are deleted.'
          : 'AdGuard connection saved. Saving does not test it; if history is on, its polls use this connection from now on.')
        setRevision((value) => value + 1)
      }
    } catch (cause) {
      if (current !== generation.current) return
      const message = cause instanceof Error ? cause.message : String(cause)
      // Someone changed the connection or the history schedule since the form opened: nothing was changed. Show what is true now.
      if (cause instanceof ApiError && cause.status === 409) { setEditing(false); setError(`Nothing was changed: ${message}`); setHistoryEpoch((value) => value + 1); setRevision((value) => value + 1) }
      else setError(message)
    } finally { setPassword(''); setControllerPassword(''); setBusy(false) }
  }
  async function checkAdGuard() {
    const current = ++generation.current
    setBusy(true); setCheckRunning(true); setError(''); setCheckError(''); setResult(null); setNotice('')
    try { const response = await api.checkAdguard(); if (current === generation.current) setResult(response) }
    catch (cause) { if (current === generation.current) setCheckError(cause instanceof Error ? cause.message : String(cause)) }
    finally { if (current === generation.current) { setBusy(false); setCheckRunning(false) } }
  }
  async function checkWG() {
    const current = ++wgGeneration.current
    setWGBusy(true); setWGError(''); setWireguard(null)
    try {
      const response = await api.checkWireGuard(deviceID)
      if (response.device_id !== deviceID) throw new Error('The controller returned a different device')
      if (current === wgGeneration.current) setWireguard(response)
    } catch (cause) { if (current === wgGeneration.current) setWGError(cause instanceof Error ? cause.message : String(cause)) }
    finally { if (current === wgGeneration.current) setWGBusy(false) }
  }

  // What is true, not what is hoped: saved settings are "configured" until a check you ran says otherwise.
  const adguardState = configError ? 'Settings unavailable' : !config ? 'Loading…' : !config.configured ? 'Not connected'
    : checkRunning ? 'Checking…'
    : checkError ? 'Last check failed'
    : result ? (result.state === 'observed' ? 'Last check: observed' : result.state === 'partial' ? 'Last check: partial' : 'Last check: service unavailable')
    : 'Configured endpoint, not checked'
  return <div className="integrations-page settings-sections">
    <p className="settings-note">These checks do not create VPN tunnels, change DNS protection, install packages, or alter your network. Nothing is polled automatically until the Owner turns AdGuard Home history on or adds an SNMP device, and nothing is published until the Owner turns MQTT publishing on.</p>

    <Group title="AdGuard Home" anchor="integrations-adguard"
      description={<>Review DNS protection and aggregate statistics from your own AdGuard Home service. <strong className="integration-state">{adguardState}</strong></>}>
      <Disclosure summary="What this reads: AdGuard Home">
        <p>Domain lists and client query logs are not collected. The controller asks your AdGuard Home service for its running state, whether protection is on and aggregate counters when you press Check AdGuard. If the Owner turns history on, it also reads the statistics on that schedule and stores only the hourly totals of DNS queries and of queries blocked by filtering rules. Top domains and top clients in AdGuard Home’s answer are never read or stored.</p>
      </Disclosure>
      {configError && <>
        <div role="alert"><Banner tone="critical">Connection settings unavailable: {configError}</Banner></div>
        <p className="settings-note">The controller could not read the saved settings. This does not mean the connection is unconfigured. Retry, or ask the Owner to remove the saved connection and set it up again.</p>
        <div className="settings-actions">
          <Button disabled={busy || editing} onClick={() => setRevision((value) => value + 1)}>Retry loading settings</Button>
          {owner && <Button disabled={busy || editing || fallbackRevision == null} onClick={() => beginEdit(true)}>Remove saved connection</Button>}
        </div>
      </>}
      {!config && !configError && <div role="status" className="settings-loading">Loading connection settings…</div>}
      {error && <p role="alert" className="integration-error">{error}</p>}
      {checkError && <p role="alert" className="integration-error">{checkError}</p>}
      {notice && <p role="status" className="settings-note">{notice}</p>}
      {config && <>
        <div className="integration-props">
          <Row label="Endpoint">{config.configured ? <span className="integration-value">{config.url}</span> : <span className="settings-muted">Not connected</span>}</Row>
          {config.configured && <>
            <Row label="Username">{config.username || <span className="settings-muted">None</span>}</Row>
            <Row label="Password">{config.has_password ? 'Saved' : <span className="settings-muted">Not saved</span>}</Row>
            <Row label="Certificate pin">{config.tls_fingerprint ? <code className="integration-value">{config.tls_fingerprint}</code> : <span className="settings-muted">None; normal certificate validation</span>}</Row>
          </>}
        </div>
        <div className="settings-actions">
          {canCheck && config.configured && <Button kind="primary" disabled={busy || editing} onClick={() => void checkAdGuard()}>{busy ? 'Checking…' : 'Check AdGuard'}</Button>}
          {owner && <Button disabled={busy} onClick={() => beginEdit()}>{config.configured ? 'Edit connection' : 'Connect AdGuard'}</Button>}
          {owner && config.configured && <Button disabled={busy} onClick={() => beginEdit(true)}>Remove connection</Button>}
          <Button disabled={busy || editing} onClick={() => setRevision((value) => value + 1)}>Refresh settings</Button>
        </div>
        {!canCheck && <p className="settings-readonly">{isDemo ? 'The demo never connects to an external DNS service.' : 'An Admin or Owner can run checks; only the Owner can change this connection.'}</p>}
      </>}
      {editing && owner && <form className="integration-form" onSubmit={(event) => void save(event)}>
        <h3>{removing ? 'Remove the saved connection?' : 'Connection settings'}</h3>
        {!removing && <fieldset disabled={busy}>
          <Field label="AdGuard HTTPS origin" type="url" required value={url} placeholder="https://dns.example:3000" onChange={(event) => setURL(event.target.value)} />
          <Field label="AdGuard username" value={username} autoComplete="off" onChange={(event) => setUsername(event.target.value)} />
          {config?.configured && <label className="integration-checkbox"><input type="checkbox" checked={replacePassword} onChange={(event) => { setReplacePassword(event.target.checked); setPassword('') }} />Replace the saved AdGuard password</label>}
          {(!config?.configured || replacePassword) && <Field label="AdGuard password" type="password" value={password} autoComplete="new-password" onChange={(event) => setPassword(event.target.value)} />}
          <Field label="TLS certificate SHA-256 pin (optional)" value={fingerprint} autoComplete="off" onChange={(event) => setFingerprint(event.target.value)} />
          <p className="settings-note">Use a trusted HTTPS origin without a path, query, or embedded credentials. A pin explicitly trusts one certificate; obtain it through a trusted channel. Blank uses normal certificate validation. Changing origin, username, or pin requires an explicit replacement password.</p>
          {config?.configured && sameOrigin(url, config.url) === false && <p className="settings-note"><strong>Saving a different server deletes the AdGuard Home history stored from the current one.</strong> New credentials or a new pin for the same server keep it.</p>}
        </fieldset>}
        <p className="settings-note">{removing ? 'This removes only the controller connection and saved credentials, turns history off and deletes the stored AdGuard Home history. AdGuard keeps running unchanged.' : 'Credentials are encrypted by the controller keyring. Saving does not test or change AdGuard. Confirm your controller identity to continue.'}</p>
        <Field label="Your controller password" type="password" required disabled={busy} value={controllerPassword} autoComplete="current-password" onChange={(event) => setControllerPassword(event.target.value)} />
        <div className="settings-actions"><Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…' : removing ? 'Confirm removal' : 'Save connection'}</Button><Button disabled={busy} onClick={() => { setEditing(false); setError(''); setPassword(''); setControllerPassword('') }}>Cancel</Button></div>
      </form>}
      {result && <section className="integration-result" aria-label="AdGuard observations">
        <h3>{result.state === 'observed' ? 'Service observations' : result.state === 'partial' ? 'Some observations unavailable' : 'Service unavailable'}</h3>
        <p className="settings-note">{result.source_url} · Checked {dateTimeMs(result.checked_at)}{result.version && ` · ${result.version}`}</p>
        <div className="integration-props">
          <Row label="Service">{result.running === true ? 'Running' : result.running === false ? 'Stopped' : 'Unavailable'}</Row>
          <Row label="Protection">{flag(result.protection_enabled)}</Row>
          <Row label="DNS queries">{decimal(result.dns_queries)}</Row>
          <Row label="Filtered queries">{decimal(result.blocked_filtering)}</Row>
          <Row label="Average processing"><Quantity text={latency(result.avg_processing_ms)} /></Row>
        </div>
        <p className="settings-note">Counts cover the statistics window configured by AdGuard Home; they are not lifetime totals or a controller-selected reporting window.</p>
        {result.notes?.length > 0 && <ul className="integration-notes">{result.notes.map((note) => <li key={note}>{note}</li>)}</ul>}
      </section>}
      {/* Its own read: a connection that cannot be read must not hide the history, or the switch that turns it off. */}
      <AdGuardHistory key={historyEpoch} session={session} connection={configError ? 'unreadable' : !config ? 'loading' : config.configured ? 'configured' : 'none'}
        endpoint={config?.configured ? config.url : undefined} connectionRevision={config?.configured ? config.revision : undefined}
        onScheduleSaved={scheduleSaved} onConflict={() => setRevision((value) => value + 1)} refresh={revision} />
    </Group>

    <SNMPDevices session={session} />

    <MQTTPublish session={session} />

    <Group title="WireGuard" anchor="integrations-wireguard"
      description="Read peer handshakes and transfer counters through the optional router helper. The existing agent-free controller does not need this helper.">
      <Disclosure summary="What this reads: WireGuard">
        <p>Peer handshake times and cumulative transfer counters, read from the router helper for the device you pick, only when you press Check WireGuard.</p>
      </Disclosure>
      <label className="settings-row integration-device-picker"><span className="settings-row-label">Router</span><select value={deviceID || ''} onChange={(event) => setDeviceID(Number(event.target.value))}>
        <option value="" disabled>Select an adopted device</option>{devices.filter((device) => device.adopted).map((device) => <option key={device.id} value={device.id}>{device.name || device.host}</option>)}
      </select></label>
      <div className="settings-actions">
        {canCheck && <Button kind="primary" disabled={wgBusy || !deviceID} onClick={() => void checkWG()}>{wgBusy ? 'Checking WireGuard…' : 'Check WireGuard'}</Button>}
      </div>
      <p className="settings-note">Manual helper installation and a separate scoped read grant are required. No private or pre-shared key is requested. Handshake age is not proof of end-to-end VPN connectivity.</p>
      <p className="settings-note">Without the helper, the polled peer list is on each device&rsquo;s WireGuard tab{deviceID ? <> (<a href={`/devices?open=${deviceID}&tab=wireguard`}>open it for this router</a>)</> : null}. This check makes no router call while the device is paused or when this controller does not poll routers.</p>
      {!canCheck && <p className="settings-readonly">{isDemo ? 'This demo does not contact a router.' : 'An Admin or Owner can request this read-only check.'}</p>}
      {wgError && <p role="alert" className="integration-error">WireGuard check unavailable: {wgError}</p>}
      {wireguard && <section className="integration-result" aria-label="WireGuard observations">
        <h3>{wireguard.state === 'observed' ? 'Peer observations' : wireguard.state === 'partial' ? 'Partial peer observations' : 'WireGuard unavailable'}</h3>
        <p className="settings-note">Checked {dateTimeMs(wireguard.checked_at)}. Counters are cumulative, not rates.</p>
        {wireguard.state === 'observed' && wireguard.interfaces.length === 0 && <p className="settings-note">No WireGuard interfaces were reported.</p>}
        {wireguard.interfaces.map((iface) => <div className="wireguard-interface" key={iface.name}>
          <h4>{iface.name}</h4>{iface.peers.length === 0 && <p className="settings-note">No peers reported for this interface.</p>}
          {iface.peers.map((peer) => <article className="wireguard-peer" key={peer.public_key}>
            <code title={peer.public_key}>{peer.public_key.slice(0, 14)}…</code>
            <div className="integration-props">
              <Row label="Last handshake">{peer.handshake_state === 'never' ? 'No handshake yet' : peer.last_handshake == null ? 'Unavailable' : dateTimeMs(peer.last_handshake)}</Row>
              <Row label="Received"><Quantity text={bytes(peer.rx_bytes)} /></Row>
              <Row label="Sent"><Quantity text={bytes(peer.tx_bytes)} /></Row>
            </div>
          </article>)}
        </div>)}
        {wireguard.notes?.length > 0 && <ul className="integration-notes">{wireguard.notes.map((note) => <li key={note}>{note}</li>)}</ul>}
      </section>}
    </Group>
  </div>
}
