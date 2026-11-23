import { useEffect, useId, useRef, useState } from 'react'
import { ApiError, api, isDemo } from '../lib/api'
import type { SessionInfo } from '../lib/api'
import type { MQTTSetting, MQTTTestResult } from '../lib/integrations'
import { Banner, Button, Field } from '../components/ui'
import { Group, Row } from '../components/SettingsParts'
import { dateTimeMs } from '../lib/format'

type Mode = 'edit' | 'remove' | 'on' | 'off' | null

const message = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)
const seconds = (value: number | null) => value == null ? null : dateTimeMs(value * 1000)

/** What is true now: off is the default, and "connected" is the publisher's own last word, not a promise. */
function connectionText(setting: MQTTSetting): string {
  if (!setting.configured) return 'No broker saved'
  if (!setting.enabled) return 'Off (default): no state or alert is sent'
  switch (setting.status.state) {
    case 'connected': return 'On: connected to the broker'
    case 'retrying': return 'On: broker unavailable, retrying'
    case 'connecting': return 'On: connecting'
    default: return 'On: starting'
  }
}

/** MQTT publishing (D31): owner-only, off by default, publish only. */
export function MQTTPublish({ session }: { session: SessionInfo }) {
  const owner = session.role === 'owner' && !isDemo
  const [setting, setSetting] = useState<MQTTSetting | null>(null)
  const [loadError, setLoadError] = useState('')
  // Only settings the controller holds but cannot read are worth removing; any other load failure is retried.
  const [unreadable, setUnreadable] = useState(false)
  const [revision, setRevision] = useState(0)
  const [mode, setMode] = useState<Mode>(null)
  const [host, setHost] = useState('')
  const [port, setPort] = useState('1883')
  const [tls, setTLS] = useState(false)
  const [fingerprint, setFingerprint] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [replacePassword, setReplacePassword] = useState(false)
  const [prefix, setPrefix] = useState('')
  const [controllerPassword, setControllerPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [test, setTest] = useState<MQTTTestResult | null>(null)
  const generation = useRef(0)
  const consequence = useId()
  const form = useRef<HTMLFormElement>(null)
  const actions = useRef<HTMLDivElement>(null)
  const controllerPasswordField = useRef<HTMLInputElement>(null)
  // Where the keyboard goes after the next render: into the form just
  // opened, back to the button that opened it, or to the password refused.
  const focusNext = useRef<{ to: 'form' } | { to: 'actions'; label: string } | { to: 'password' } | null>(null)
  const opener = useRef('')
  // The setting's revision when the form opened: the server refuses a save, or turning publishing on, from a form another change outdated.
  const openedRevision = useRef(0)

  useEffect(() => {
    const next = focusNext.current
    if (!next) return
    focusNext.current = null
    if (next.to === 'form') form.current?.querySelector<HTMLElement>('input:not([disabled])')?.focus()
    else if (next.to === 'password') controllerPasswordField.current?.focus()
    else {
      const buttons = [...(actions.current?.querySelectorAll('button') ?? [])]
      ;(buttons.find((button) => button.textContent === next.label) ?? buttons[0])?.focus()
    }
  })

  useEffect(() => {
    if (!owner) return
    const current = ++generation.current
    setLoadError(''); setUnreadable(false)
    api.mqtt().then((value) => { if (current === generation.current) setSetting(value) })
      .catch((cause) => {
        if (current !== generation.current) return
        setLoadError(message(cause)); setUnreadable(cause instanceof ApiError && cause.status === 503)
      })
    return () => { generation.current++ }
  }, [owner, revision])

  if (!owner) {
    return <Group title="MQTT publishing" anchor="integrations-mqtt"
      description="Publishes router state and alerts to your own MQTT broker. Off by default.">
      <p className="settings-readonly">{isDemo ? 'The demo never connects to a broker.' : 'Only the Owner can see and change MQTT publishing.'}</p>
    </Group>
  }

  function begin(next: Mode) {
    opener.current = next === 'on' || next === 'off' ? '' : document.activeElement?.textContent ?? ''
    focusNext.current = { to: 'form' }
    setMode(next); setError(''); setNotice(''); setControllerPassword(''); setPassword(''); setReplacePassword(false)
    openedRevision.current = setting?.revision ?? 0
    if (next === 'edit') {
      setHost(setting?.host ?? ''); setPort(String(setting?.configured ? setting.port : 1883)); setTLS(setting?.tls ?? false)
      setFingerprint(setting?.tls_fingerprint ?? ''); setUsername(setting?.username ?? ''); setPrefix(setting?.configured ? setting.topic_prefix : '')
    }
  }
  // Back to the button that opened the form; after on or off, to the toggle, whose words have changed.
  function close() { focusNext.current = { to: 'actions', label: opener.current }; setMode(null) }
  function cancel() { close(); setError(''); setPassword(''); setControllerPassword('') }

  async function submit(event: React.FormEvent) {
    event.preventDefault()
    const current = ++generation.current
    const action = mode
    setBusy(true); setError(''); setNotice(''); setTest(null)
    try {
      await api.reauthenticate(controllerPassword)
      if (action === 'remove') {
        await api.deleteMqtt()
        if (current === generation.current) { setPassword(''); setNotice('Broker removed. Nothing is published.'); setRevision((value) => value + 1) }
      } else if (action === 'on' || action === 'off') {
        const result = await api.setMqttEnabled(action === 'on', openedRevision.current)
        if (current === generation.current) {
          setSetting(result)
          setNotice(!result.changed ? `Publishing was already ${action}. Nothing was changed.`
            : action === 'on' ? 'Publishing is on. The controller connects to the broker and sends what is listed above.'
              : 'Publishing is off. The connection was closed, the broker marks the controller "offline", and nothing more is sent.')
        }
      } else {
        const result = await api.saveMqtt({ host, port: Number(port), tls, tls_fingerprint: fingerprint, username, topic_prefix: prefix,
          expected_revision: openedRevision.current, ...(!setting?.configured || replacePassword ? { password } : {}) })
        if (current === generation.current) {
          setSetting(result); setPassword('')
          setNotice(!result.changed ? 'Nothing differed from the saved settings, so nothing was changed.'
            : result.enabled ? 'Broker saved. The old connection was closed; publishing stays on and reconnects with the new settings.'
              : 'Broker saved. Publishing is still off, so nothing has been sent.')
        }
      }
      if (current === generation.current) close()
    } catch (cause) {
      if (current !== generation.current) return
      setError(message(cause))
      // Another change happened since this form opened: show what is saved now, not the outdated form.
      if (cause instanceof ApiError && (cause.body as { code?: string } | undefined)?.code === 'stale') { setPassword(''); close(); setRevision((value) => value + 1) }
      // A refused controller password keeps the broker password typed, so a retry cannot save an empty one.
      else focusNext.current = { to: 'password' }
    }
    finally { setControllerPassword(''); setBusy(false) }
  }

  async function runTest(shown: number) {
    const current = ++generation.current
    setBusy(true); setError(''); setNotice(''); setTest(null)
    try { const result = await api.testMqtt(shown); if (current === generation.current) setTest(result) }
    catch (cause) {
      if (current !== generation.current) return
      setError(message(cause))
      // The settings shown are not the ones saved: show what is saved now.
      if (cause instanceof ApiError && (cause.body as { code?: string } | undefined)?.code === 'stale') setRevision((value) => value + 1)
    }
    finally { if (current === generation.current) setBusy(false) }
  }

  const s = setting
  return <Group title="MQTT publishing" anchor="integrations-mqtt"
    description={<>Publishes router state and alerts to your own MQTT broker. It only publishes: it never subscribes, so nothing on the broker can change the controller or a router. {s && <strong className="integration-state">{connectionText(s)}</strong>}</>}>
    {loadError && <>
      <div role="alert"><Banner tone="critical">MQTT settings unavailable: {loadError}</Banner></div>
      <div className="settings-actions">
        <Button disabled={busy} onClick={() => setRevision((value) => value + 1)}>Retry loading settings</Button>
        {unreadable && <Button disabled={busy || mode !== null} onClick={() => begin('remove')}>Remove saved broker</Button>}
      </div>
    </>}
    {!s && !loadError && <div role="status" className="settings-loading">Loading MQTT settings…</div>}
    {error && <p role="alert" className="integration-error">{error}</p>}
    {notice && <p role="status" className="settings-note">{notice}</p>}
    {s && <>
      <section className="integration-result" aria-labelledby={`${consequence}-sees`}>
        <h3 id={`${consequence}-sees`}>What the broker will receive</h3>
        <ul className="integration-notes mqtt-disclosure">{s.disclosure.map((line) => <li key={line}>{line}</li>)}</ul>
        <p className="settings-note">{s.caveat}</p>
      </section>
      <div className="integration-props">
        <Row label="Publishing">{s.enabled ? 'On' : 'Off (default)'}</Row>
        <Row label="Broker">{s.configured ? <span className="integration-value">{s.host}:{s.port}{s.tls ? ' over TLS' : ', not encrypted'}</span> : <span className="settings-muted">None saved</span>}</Row>
        {s.configured && <>
          <Row label="Certificate pin">{!s.tls ? <span className="settings-muted">Not used without TLS</span> : s.tls_fingerprint ? <code className="integration-value">{s.tls_fingerprint}</code> : <span className="settings-muted">None; normal certificate validation</span>}</Row>
          <Row label="Username">{s.username || <span className="settings-muted">None</span>}</Row>
          <Row label="Password">{s.has_password ? 'Saved, encrypted' : <span className="settings-muted">Not saved</span>}</Row>
          <Row label="Client identifier"><code className="integration-value">{s.client_id}</code></Row>
          <Row label="Topics"><span className="integration-value"><code>{s.topics.devices}</code> (retained), <code>{s.topics.wan}</code> (retained), <code>{s.topics.alerts}</code>, <code>{s.topics.status}</code> (retained)</span></Row>
          {s.enabled && <>
            <Row label="Last published">{seconds(s.status.last_publish_at) ?? <span className="settings-muted">Nothing yet since the last change</span>}</Row>
            <Row label="Messages sent since the last change">{s.status.published}</Row>
            {(s.status.queued_alerts > 0 || s.status.dropped_alerts > 0) && <Row label="Alerts waiting">{`${s.status.queued_alerts} waiting, ${s.status.dropped_alerts} dropped while the broker was unavailable`}</Row>}
          </>}
          {s.status.last_error && <Row label="Last broker error"><span className="integration-value">{s.status.last_error}{s.status.last_error_at != null && ` (${seconds(s.status.last_error_at)})`}</span></Row>}
          {s.changed_at != null && <Row label="Last changed">{`${seconds(s.changed_at)}${s.changed_by ? ` by ${s.changed_by}` : ''}`}</Row>}
        </>}
      </div>
      {mode === null && <div className="settings-actions" ref={actions}>
        {s.configured && <Button kind="primary" disabled={busy} onClick={() => begin(s.enabled ? 'off' : 'on')}>{s.enabled ? 'Turn publishing off' : 'Turn publishing on'}</Button>}
        {s.configured && <Button disabled={busy} onClick={() => void runTest(s.revision)}>{busy ? 'Testing…' : 'Test connection'}</Button>}
        <Button kind={s.configured ? undefined : 'primary'} disabled={busy} onClick={() => begin('edit')}>{s.configured ? 'Edit broker' : 'Set up a broker'}</Button>
        {s.configured && <Button disabled={busy} onClick={() => begin('remove')}>Remove broker</Button>}
        {s.configured && <Button disabled={busy} onClick={() => setRevision((value) => value + 1)}>Refresh</Button>}
      </div>}
      {s.configured && mode === null && <p className="settings-note">{s.enabled
        ? 'Test connection connects with its own client identifier and sends one message to the test topic.'
        : 'Publishing is off, so Test connection only connects and disconnects: it sends no message.'}</p>}
      {/* Always present, so a finished test is announced; a failure is an alert. */}
      <div role="status">{test && <section className="integration-result" aria-label="MQTT test result">
        <h3>{test.state === 'published' ? 'Broker login succeeded and one test message was published'
          : test.state === 'connected' ? 'Broker login succeeded. No MQTT message was published.' : 'Test failed'}</h3>
        <p className="settings-note">Checked {seconds(test.checked_at)}{test.topic && <> · <code>{test.topic}</code></>}</p>
        {test.error && <p role="alert" className="integration-error">{test.error}</p>}
      </section>}</div>
    </>}
    {mode !== null && (s || mode === 'remove') && <form ref={form} className="integration-form" onSubmit={(event) => void submit(event)}>
      <h3>{mode === 'remove' ? 'Remove the saved broker?' : mode === 'on' ? 'Turn publishing on?' : mode === 'off' ? 'Turn publishing off?' : 'Broker settings'}</h3>
      {mode === 'edit' && <fieldset disabled={busy}>
        <Field label="Broker host name or IP address" required value={host} autoComplete="off" placeholder="mqtt.home.example" onChange={(event) => setHost(event.target.value)} />
        <Field label="Port" type="number" inputMode="numeric" min={1} max={65535} required value={port} onChange={(event) => setPort(event.target.value)} />
        <label className="integration-checkbox"><input type="checkbox" checked={tls} onChange={(event) => { setTLS(event.target.checked); if (!event.target.checked) setFingerprint(''); if (port === (event.target.checked ? '1883' : '8883')) setPort(event.target.checked ? '8883' : '1883') }} />Use TLS</label>
        {!tls && <p className="settings-note">Without TLS the broker password and every message cross the network unencrypted.</p>}
        {tls && <Field label="TLS certificate SHA-256 pin (optional)" value={fingerprint} autoComplete="off" aria-describedby={`${consequence}-pin`} onChange={(event) => setFingerprint(event.target.value)} />}
        {tls && <p className="settings-note" id={`${consequence}-pin`}>64 hexadecimal characters, colons allowed. A pin trusts exactly one certificate; blank uses normal validation.</p>}
        <Field label="Broker username (optional)" value={username} autoComplete="off" onChange={(event) => setUsername(event.target.value)} />
        {s?.configured && <label className="integration-checkbox"><input type="checkbox" checked={replacePassword} onChange={(event) => { setReplacePassword(event.target.checked); setPassword('') }} />{s.has_password ? 'Replace the saved broker password' : 'Set a broker password'}</label>}
        {(!s?.configured || replacePassword) && <Field label="Broker password (optional)" type="password" value={password} autoComplete="new-password" onChange={(event) => setPassword(event.target.value)} />}
        {s?.configured && <p className="settings-note">Changing the broker, port, TLS, pin or username needs the broker password again, or an intentionally empty one.</p>}
        <Field label="Topic prefix" value={prefix} autoComplete="off" placeholder={s?.default_topic_prefix ?? 'oonfeewrt'} onChange={(event) => setPrefix(event.target.value)} />
        <p className="settings-note">Loopback, link-local and cloud-metadata addresses are refused.</p>
      </fieldset>}
      <p className="settings-note" id={consequence}>{mode === 'remove'
        ? 'This deletes the broker settings and saved password and stops publishing. The status, internet and router states kept on the broker stay there until you clear them on the broker.'
        : mode === 'on'
          ? 'The controller connects and sends the broker everything listed under "What the broker will receive": each router\'s current state at once, then changes and new alerts. No alert from before is sent.'
          : mode === 'off'
            ? 'The controller closes the connection at once and sends nothing more; if it was connected, the broker then publishes "offline" on the status topic. The broker settings are kept.'
            : s?.enabled
              ? `The broker password is encrypted by the controller keyring. Publishing is on: if anything changed, the controller connects to ${host.trim() || 'the broker'}:${port} under the prefix "${prefix.trim() || s.default_topic_prefix}" and sends every router's current state and the internet state there at once, then changes and new alerts. A changed broker or prefix leaves what the old one kept there for you to clear.`
              : 'The broker password is encrypted by the controller keyring. Saving sends nothing and does not turn publishing on.'} Confirm your controller password to continue; the change is recorded in the audit log.</p>
      <Field ref={controllerPasswordField} label="Your controller password" type="password" required disabled={busy} value={controllerPassword} autoComplete="current-password"
        aria-describedby={consequence} onChange={(event) => setControllerPassword(event.target.value)} />
      <div className="settings-actions">
        <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…'
          : mode === 'remove' ? 'Confirm removal' : mode === 'on' ? 'Confirm: turn publishing on' : mode === 'off' ? 'Confirm: turn publishing off' : 'Save broker'}</Button>
        <Button disabled={busy} onClick={cancel}>Cancel</Button>
      </div>
    </form>}
  </Group>
}
