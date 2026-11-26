import { useEffect, useId, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type { SessionInfo } from '../lib/api'
import type { MQTTSetting, MQTTTestResult } from '../lib/integrations'
import { Button, Field } from '../components/ui'
import { Group, Row } from '../components/SettingsParts'
import { dateTimeMs } from '../lib/format'

type Mode = 'edit' | 'remove' | 'on' | 'off' | 'discovery-on' | 'discovery-off' | 'discovery-prefix' | null
type ActionGroup = 'publishing' | 'discovery'

/** A first load quicker than this shows nothing, so the section does not flash a placeholder (design direction 4.10). */
const LOADING_DELAY_MS = 150
/** After this long a first load adds "Still loading…" (design direction 4.10). */
const STILL_LOADING_MS = 10_000

const message = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)
const seconds = (value: number | null) => value == null ? null : dateTimeMs(value * 1000)

/** What is true now: off is the default, and "connected" is the publisher's own last word, not a promise. */
function connectionText(setting: MQTTSetting): string {
  // The demo's broker is made up; its status says so itself rather than in a note below a live-sounding line.
  if (isDemo) return setting.enabled ? 'On (simulated): the demo has no broker' : 'Off (simulated)'
  if (!setting.configured) return 'No broker saved'
  if (!setting.enabled) return 'Off (default): no state or alert is sent'
  switch (setting.status.state) {
    case 'connected': return 'On: connected to the broker'
    case 'retrying': return 'On: broker unavailable, retrying'
    case 'connecting': return 'On: connecting'
    default: return 'On: starting'
  }
}

/** Beside the state: since when it is connected, or why and since when it is retrying. */
function connectionDetail(setting: MQTTSetting): string {
  if (!setting.configured || !setting.enabled) return ''
  const { state, connected_at, last_error, last_error_at } = setting.status
  if (state === 'connected' && connected_at != null) return `since ${seconds(connected_at)}`
  if (state === 'retrying' && last_error) return `${last_error}${last_error_at != null ? ` (${seconds(last_error_at)})` : ''}`
  return ''
}

function discoveryText(setting: MQTTSetting): string {
  if (isDemo) return setting.discovery.enabled ? 'On (simulated): no Home Assistant is behind the demo' : 'Off (simulated)'
  if (!setting.discovery.enabled) return 'Off (default): nothing is announced to Home Assistant'
  if (!setting.enabled) return 'On, but publishing is off: nothing is sent until publishing is on'
  return 'On: Home Assistant can add these devices'
}

/** Home Assistant's own birth and will topic unless its MQTT options change it (refs: "By default, Home Assistant sends online and offline to homeassistant/status"). */
const HA_STATUS_TOPIC = 'homeassistant/status'

/** The server's rule for a discovery prefix: 1 to 64 characters, levels of letters, digits, hyphens or underscores. Blank is the default. */
const PREFIX_RULE = 'Up to 64 letters, digits, hyphens or underscores, in levels separated by single slashes.'
function validDiscoveryPrefix(value: string): boolean {
  const prefix = value.trim()
  return prefix === '' || (prefix.length <= 64 && prefix.split('/').every((level) => /^[A-Za-z0-9_-]+$/.test(level)))
}

/** A warning when the controller's status topic is Home Assistant's own: its birth message would mark the controller available. */
function statusCollision(topicPrefix: string): string {
  return `${topicPrefix}/status` === HA_STATUS_TOPIC
    ? `The topic prefix “${topicPrefix}” makes the controller’s status topic “${HA_STATUS_TOPIC}”, which Home Assistant uses for its own online and offline messages. Home Assistant could then show these devices as available while the controller is disconnected.`
    : ''
}

/** What a confirmation will do now, given both switches. Phase 19's own sentences come first, word for word. */
function consequenceText(mode: Mode, s: MQTTSetting | null, form: { host: string; port: string; prefix: string; discoveryPrefix: string }): string {
  const discoveryOn = s?.discovery.enabled ?? false
  const publishing = s?.enabled ?? false
  const topic = s?.discovery.topic ?? ''
  // What the next connection clears: the messages recorded as kept, under the prefix they were announced under, which can differ from the saved one.
  const retained = s?.discovery.retained_prefix ?? ''
  const earlier = retained ? `the discovery messages still kept under "${retained}"` : 'any discovery messages it announced earlier'
  const collision = s ? statusCollision(s.topic_prefix) !== '' : false
  switch (mode) {
    case 'remove':
      return 'This deletes the broker settings and saved password and stops publishing. The status, internet and router states kept on the broker stay there until you clear them on the broker.'
        + (discoveryOn ? ' Home Assistant discovery is turned off as well.' : '')
        + ' Any discovery messages still on the broker also stay there until you clear them on the broker.'
    case 'on':
      return 'The controller connects and sends the broker everything listed under "What the broker will receive": each router\'s current state at once, then changes and new alerts. No alert from before is sent.'
        + (discoveryOn ? ` Home Assistant discovery is on, so it also sends a kept discovery message under "${topic}" for itself and for each adopted router.` : '')
    case 'off':
      return 'The controller closes the connection at once and sends nothing more; if it was connected, the broker then publishes "offline" on the status topic. The broker settings are kept.'
        + (discoveryOn ? ` Discovery stays on but sends nothing; its messages stay on the broker, so Home Assistant normally shows these devices as unavailable until publishing is on again${collision ? ', but with the topic prefix warned about below it may show them as available' : ''}.` : '')
    case 'discovery-on':
      return publishing
        ? `The controller reconnects and sends a kept message under "${topic}" for itself and for each adopted router, as listed under "Home Assistant discovery", and again on every connection. Home Assistant can add these devices when its MQTT discovery is enabled and listening on this prefix.`
        : 'Discovery turns on, but nothing is sent while publishing is off. When publishing is next turned on, the controller sends the discovery messages listed under "Home Assistant discovery".'
    case 'discovery-off':
      return publishing
        ? `The controller reconnects and clears ${earlier} with empty kept messages; a Home Assistant listening on that prefix then removes those devices and their entities. Router and internet states are still published.`
        : `No new announcement is made. Nothing is sent now, because publishing is off; on the next successful connection the controller clears ${earlier} with empty kept messages, and a Home Assistant listening on that prefix then removes those devices and their entities.`
    case 'discovery-prefix': {
      if (!validDiscoveryPrefix(form.discoveryPrefix)) return 'This prefix can’t be saved. Nothing changes until it is valid.'
      const next = form.discoveryPrefix.trim() || (s?.discovery.default_prefix ?? 'homeassistant')
      if (!discoveryOn) return 'Discovery is off, so nothing is announced under either prefix.'
      if (next === s?.discovery.prefix) return `This is the saved prefix, "${next}". Saving it changes nothing and sends nothing.`
      // Back to the prefix the broker still holds: nothing there to clear first, its messages are announced again in place.
      if (next === retained) return publishing
        ? `The controller reconnects and announces again under "${next}", replacing the discovery messages kept there.`
        : `Nothing is sent now, because publishing is off. On the next successful connection, the controller announces again under "${next}".`
      return publishing
        ? `The controller reconnects, clears ${earlier} and announces under "${next}".`
        : `Nothing is sent now, because publishing is off. On the next successful connection, the controller clears ${earlier} and announces under "${next}".`
    }
    default:
      return publishing
        ? `The broker password is encrypted by the controller keyring. Publishing is on: if anything changed, the controller connects to ${form.host.trim() || 'the broker'}:${form.port} under the prefix "${form.prefix.trim() || s?.default_topic_prefix}" and sends every router's current state and the internet state there at once, then changes and new alerts. A changed broker or prefix leaves what the old one kept there for you to clear.`
        : 'The broker password is encrypted by the controller keyring. Saving sends nothing and does not turn publishing on.'
  }
}

/** MQTT publishing (D31): owner-only, off by default, publish only. */
export function MQTTPublish({ session }: { session: SessionInfo }) {
  const owner = session.role === 'owner' && !isDemo
  // The demo shows its synthetic broker setting read-only, with no action.
  const readable = owner || isDemo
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
  const [discoveryPrefix, setDiscoveryPrefix] = useState('')
  const [loading, setLoading] = useState<'hidden' | 'shown' | 'slow'>('hidden')
  const [controllerPassword, setControllerPassword] = useState('')
  const [busy, setBusy] = useState(false)
  // Errors that are not about an open form: a test, a stale form, a load. A form's own error sits in the form, by the field to correct.
  const [error, setError] = useState('')
  // 'form' is a change refused after the controller password was accepted: shown in the form, but not on the password field.
  const [formError, setFormError] = useState<{ field: 'prefix' | 'password' | 'form'; text: string } | null>(null)
  const [notice, setNotice] = useState<{ group: ActionGroup; text: string } | null>(null)
  const [test, setTest] = useState<MQTTTestResult | null>(null)
  const generation = useRef(0)
  const consequence = useId()
  const form = useRef<HTMLFormElement>(null)
  const actions = useRef<HTMLDivElement>(null)
  const discoveryActions = useRef<HTMLDivElement>(null)
  const loadActions = useRef<HTMLDivElement>(null)
  const controllerPasswordField = useRef<HTMLInputElement>(null)
  const discoveryPrefixField = useRef<HTMLInputElement>(null)
  // Where the keyboard goes after the next render: into the form just
  // opened, back to the button that opened it, or to the field refused.
  const focusNext = useRef<{ to: 'form' } | { to: 'actions'; group: ActionGroup; label: string } | { to: 'password' } | { to: 'prefix' } | null>(null)
  const opener = useRef<{ group: ActionGroup; label: string }>({ group: 'publishing', label: '' })
  // The setting's revision when the form opened: the server refuses a save, or turning publishing on, from a form another change outdated.
  const openedRevision = useRef(0)

  useEffect(() => {
    const next = focusNext.current
    if (!next) return
    focusNext.current = null
    if (next.to === 'form') form.current?.querySelector<HTMLElement>('input:not([disabled])')?.focus()
    else if (next.to === 'password') controllerPasswordField.current?.focus()
    else if (next.to === 'prefix') discoveryPrefixField.current?.focus()
    else {
      // With no settings loaded (a 503), the only buttons are those under the load error.
      const group = next.group === 'discovery' ? discoveryActions : actions
      const row = group.current ?? actions.current ?? loadActions.current
      const buttons = [...(row?.querySelectorAll('button') ?? [])]
      ;(buttons.find((button) => button.textContent === next.label) ?? buttons[0])?.focus()
    }
  })

  useEffect(() => {
    if (!readable) return
    const current = ++generation.current
    setLoadError(''); setUnreadable(false); setLoading('hidden')
    // Only a first load is drawn as loading; settings loaded earlier stay shown while they are read again.
    const shown = window.setTimeout(() => setLoading('shown'), LOADING_DELAY_MS)
    const slow = window.setTimeout(() => setLoading('slow'), STILL_LOADING_MS)
    const settle = () => { window.clearTimeout(shown); window.clearTimeout(slow); setLoading('hidden') }
    api.mqtt().then((value) => { if (current === generation.current) { settle(); setSetting(value) } })
      .catch((cause) => {
        if (current !== generation.current) return
        settle(); setLoadError(message(cause)); setUnreadable(cause instanceof ApiError && cause.status === 503)
      })
    return () => { generation.current++; window.clearTimeout(shown); window.clearTimeout(slow) }
  }, [readable, revision])

  if (!readable) {
    return <Group title="MQTT publishing" anchor="integrations-mqtt"
      description="Publishes router state and alerts to your own MQTT broker. Off by default.">
      <p className="settings-readonly">Only the Owner can see and change MQTT publishing.</p>
    </Group>
  }

  function begin(next: Mode) {
    const group: ActionGroup = next?.startsWith('discovery') ? 'discovery' : 'publishing'
    // A toggle's words change once it acts, so focus returns to the first button of its group.
    const toggles = next === 'on' || next === 'off' || next === 'discovery-on' || next === 'discovery-off'
    opener.current = { group, label: toggles ? '' : document.activeElement?.textContent ?? '' }
    focusNext.current = { to: 'form' }
    setMode(next); setError(''); setFormError(null); setNotice(null); setControllerPassword(''); setPassword(''); setReplacePassword(false)
    openedRevision.current = setting?.revision ?? 0
    if (next === 'edit') {
      setHost(setting?.host ?? ''); setPort(String(setting?.configured ? setting.port : 1883)); setTLS(setting?.tls ?? false)
      setFingerprint(setting?.tls_fingerprint ?? ''); setUsername(setting?.username ?? ''); setPrefix(setting?.configured ? setting.topic_prefix : '')
    }
    if (next === 'discovery-prefix') setDiscoveryPrefix(setting?.discovery.prefix ?? '')
  }
  // Back to the button that opened the form; after a toggle, to the first button of its group.
  function close(to: { group: ActionGroup; label: string } = opener.current) { focusNext.current = { to: 'actions', ...to }; setMode(null) }
  function cancel() { close(); setError(''); setFormError(null); setPassword(''); setControllerPassword('') }

  async function submit(event: React.FormEvent) {
    event.preventDefault()
    const action = mode
    // A prefix the server would refuse is refused here, beside the field, before the password is spent.
    if (action === 'discovery-prefix' && !validDiscoveryPrefix(discoveryPrefix)) {
      // The rule itself is the note under the field, which the field also points to.
      setFormError({ field: 'prefix', text: 'This prefix can’t be used.' }); focusNext.current = { to: 'prefix' }
      return
    }
    const current = ++generation.current
    const group: ActionGroup = action?.startsWith('discovery') ? 'discovery' : 'publishing'
    // Which step refused: the controller password, or the change itself.
    let step: 'password' | 'change' = 'password'
    setBusy(true); setError(''); setFormError(null); setNotice(null); setTest(null)
    try {
      await api.reauthenticate(controllerPassword)
      step = 'change'
      if (action === 'remove') {
        await api.deleteMqtt()
        if (current === generation.current) { setPassword(''); setNotice({ group, text: 'Broker removed. Nothing is published.' }); setRevision((value) => value + 1) }
      } else if (action === 'discovery-on' || action === 'discovery-off' || action === 'discovery-prefix') {
        const on = action === 'discovery-prefix' ? setting?.discovery.enabled ?? false : action === 'discovery-on'
        const result = await api.setMqttDiscovery(on, action === 'discovery-prefix' ? discoveryPrefix.trim() : setting?.discovery.prefix ?? '', openedRevision.current)
        if (current === generation.current) {
          setSetting(result)
          setNotice({ group, text: !result.changed ? 'Nothing differed from the saved discovery setting, so nothing was changed.'
            : action === 'discovery-on' ? (result.enabled ? 'Discovery is on. The controller reconnects and sends the discovery messages.' : 'Discovery is on. Nothing is sent until publishing is on.')
              : action === 'discovery-off' ? (result.enabled ? 'Discovery is off. The controller reconnects and clears the discovery messages.' : 'Discovery is off. The discovery messages are cleared when publishing is next on.')
                : !result.discovery.enabled ? `Discovery prefix saved: ${result.discovery.prefix}. Discovery is off, so nothing was sent.`
                  : result.enabled ? `Discovery prefix saved: ${result.discovery.prefix}. The controller reconnects, clears the old messages and sends the new ones.`
                    : `Discovery prefix saved: ${result.discovery.prefix}. Nothing is sent until publishing is on.` })
        }
      } else if (action === 'on' || action === 'off') {
        const result = await api.setMqttEnabled(action === 'on', openedRevision.current)
        if (current === generation.current) {
          setSetting(result)
          setNotice({ group, text: !result.changed ? `Publishing was already ${action}. Nothing was changed.`
            : action === 'on' ? 'Publishing is on. The controller connects to the broker and sends what is listed above.'
              : 'Publishing is off. The connection was closed, the broker marks the controller "offline", and nothing more is sent.' })
        }
      } else {
        const result = await api.saveMqtt({ host, port: Number(port), tls, tls_fingerprint: fingerprint, username, topic_prefix: prefix,
          expected_revision: openedRevision.current, ...(!setting?.configured || replacePassword ? { password } : {}) })
        if (current === generation.current) {
          setSetting(result); setPassword('')
          setNotice({ group, text: !result.changed ? 'Nothing differed from the saved settings, so nothing was changed.'
            : result.enabled ? 'Broker saved. The old connection was closed; publishing stays on and reconnects with the new settings.'
              : 'Broker saved. Publishing is still off, so nothing has been sent.' })
        }
      }
      // A saved prefix leaves the opener's words unchanged but the owner's next step is the discovery switch: the first discovery button.
      if (current === generation.current) close(action === 'discovery-prefix' ? { group: 'discovery', label: '' } : opener.current)
    } catch (cause) {
      if (current !== generation.current) return
      // Another change happened since this form opened: show what is saved now, not the outdated form.
      if (cause instanceof ApiError && (cause.body as { code?: string } | undefined)?.code === 'stale') {
        setError(message(cause)); setPassword(''); close(); setRevision((value) => value + 1)
      } else if (step === 'change' && action === 'discovery-prefix' && cause instanceof ApiError && cause.status === 400) {
        // The server's message states the rule; the note under the field states it too, so it is not repeated here.
        setFormError({ field: 'prefix', text: message(cause) }); focusNext.current = { to: 'prefix' }
      } else {
        // A refused controller password keeps the broker password typed, so a retry cannot save an empty one.
        // Only the server's refusal of the password (401) marks it wrong; anything else, such as a busy server
        // during the check or a change refused after it, is the form's error.
        const refused = step === 'password' && cause instanceof ApiError && cause.status === 401
        setFormError({ field: refused ? 'password' : 'form', text: message(cause) }); focusNext.current = { to: 'password' }
      }
    }
    finally { setControllerPassword(''); setBusy(false) }
  }

  async function runTest(shown: number) {
    const current = ++generation.current
    setBusy(true); setError(''); setNotice(null); setTest(null)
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
  const detail = s ? connectionDetail(s) : ''
  // A form opens where its button was: discovery forms inside the discovery section, the rest under the publishing actions.
  const discoveryMode = mode?.startsWith('discovery') ?? false
  // Saving the saved prefix again changes nothing, so no audit entry is written for it.
  const unchangedPrefix = mode === 'discovery-prefix' && !!s && validDiscoveryPrefix(discoveryPrefix)
    && (discoveryPrefix.trim() || s.discovery.default_prefix) === s.discovery.prefix
  const formNode = mode !== null && (s || mode === 'remove') && <form ref={form} className="integration-form" onSubmit={(event) => void submit(event)}>
      <h3>{mode === 'remove' ? 'Remove the saved broker?' : mode === 'on' ? 'Turn publishing on?' : mode === 'off' ? 'Turn publishing off?'
        : mode === 'discovery-on' ? 'Turn Home Assistant discovery on?' : mode === 'discovery-off' ? 'Turn Home Assistant discovery off?'
          : mode === 'discovery-prefix' ? 'Discovery prefix' : 'Broker settings'}</h3>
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
        <Field label="Topic prefix" value={prefix} autoComplete="off" placeholder={s?.default_topic_prefix ?? 'oonfeewrt'}
          aria-describedby={statusCollision(prefix.trim() || (s?.default_topic_prefix ?? 'oonfeewrt')) ? `${consequence}-collision` : undefined}
          onChange={(event) => setPrefix(event.target.value)} />
        {statusCollision(prefix.trim() || (s?.default_topic_prefix ?? 'oonfeewrt')) && <p className="settings-note mqtt-warning" id={`${consequence}-collision`}>{statusCollision(prefix.trim() || (s?.default_topic_prefix ?? 'oonfeewrt'))} Choose another topic prefix.</p>}
        <p className="settings-note">Loopback, link-local and cloud-metadata addresses are refused.</p>
      </fieldset>}
      {mode === 'discovery-prefix' && <fieldset disabled={busy}>
        <Field ref={discoveryPrefixField} label="Discovery prefix" value={discoveryPrefix} autoComplete="off" placeholder={s?.discovery.default_prefix ?? 'homeassistant'}
          aria-invalid={formError?.field === 'prefix' || undefined}
          aria-describedby={formError?.field === 'prefix' ? `${consequence}-prefix-error ${consequence}-prefix` : `${consequence}-prefix`}
          onChange={(event) => { setDiscoveryPrefix(event.target.value); if (formError?.field === 'prefix') setFormError(null) }} />
        {formError?.field === 'prefix' && <p className="integration-error" id={`${consequence}-prefix-error`} role="alert">{formError.text}</p>}
        <p className="settings-note" id={`${consequence}-prefix`}>{PREFIX_RULE} Home Assistant listens on “{s?.discovery.default_prefix ?? 'homeassistant'}” unless its MQTT options change it. Blank uses that default.</p>
      </fieldset>}
      <p className="settings-note" id={consequence}>{consequenceText(mode, s, { host, port, prefix, discoveryPrefix })} {unchangedPrefix
        ? 'Confirm your controller password to continue.' : 'Confirm your controller password to continue; the change is recorded in the audit log.'}</p>
      <Field ref={controllerPasswordField} label="Your controller password" type="password" required disabled={busy} value={controllerPassword} autoComplete="current-password"
        aria-invalid={formError?.field === 'password' || undefined}
        aria-describedby={formError?.field === 'password' || formError?.field === 'form' ? `${consequence}-${formError.field}-error ${consequence}` : consequence}
        onChange={(event) => setControllerPassword(event.target.value)} />
      {formError?.field === 'password' && <p className="integration-error" id={`${consequence}-password-error`} role="alert">{formError.text}</p>}
      {formError?.field === 'form' && <p className="integration-error" id={`${consequence}-form-error`} role="alert">{formError.text}</p>}
      <div className="settings-actions">
        <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…'
          : mode === 'remove' ? 'Confirm removal' : mode === 'on' ? 'Confirm: turn publishing on' : mode === 'off' ? 'Confirm: turn publishing off'
            : mode === 'discovery-on' ? 'Confirm: turn discovery on' : mode === 'discovery-off' ? 'Confirm: turn discovery off'
              : mode === 'discovery-prefix' ? 'Save discovery prefix' : 'Save broker'}</Button>
        <Button disabled={busy} onClick={cancel}>Cancel</Button>
      </div>
  </form>
  return <Group title="MQTT publishing" anchor="integrations-mqtt"
    description="Publishes router state and alerts to your own MQTT broker. It only publishes: it never subscribes, so nothing on the broker can change the controller or a router.">
    {s && <p className="mqtt-state-line"><strong className="integration-state">{connectionText(s)}</strong>{detail && <span className="mqtt-state-detail">{detail}</span>}</p>}
    {isDemo && s && <p className="settings-readonly">The demo never connects to a broker: this setting and its counts are made up.</p>}
    {loadError && <div className="mqtt-load-error" role="alert">
      <p><span className="mqtt-dot" aria-hidden="true" />{s ? 'Couldn’t refresh the MQTT settings. Showing what was loaded earlier.' : 'Couldn’t load the MQTT settings.'}</p>
      <p className="mqtt-reason">{loadError}</p>
      <div className="mqtt-load-actions" ref={loadActions}>
        <button type="button" className="mqtt-text-button" disabled={busy} onClick={() => setRevision((value) => value + 1)}>Retry</button>
        {unreadable && <Button disabled={busy || mode !== null} onClick={() => begin('remove')}>Remove saved broker</Button>}
      </div>
    </div>}
    {!s && !loadError && loading !== 'hidden' && <div className="mqtt-skeleton">
      <span className="mqtt-sr-only" role="status">{loading === 'slow' ? 'Still loading the MQTT settings…' : 'Loading the MQTT settings…'}</span>
      <div aria-hidden="true">
        <i className="mqtt-block" style={{ width: '32%' }} />
        <i className="mqtt-block" style={{ width: '88%' }} />
        <i className="mqtt-block" style={{ width: '76%' }} />
        <i className="mqtt-block" style={{ width: '54%' }} />
      </div>
      {loading === 'slow' && <p className="settings-note" aria-hidden="true">Still loading…</p>}
    </div>}
    {error && <p role="alert" className="integration-error">{error}</p>}
    {/* Without settings (a 503), a removal's notice sits under the load error; once settings are shown it sits under the publishing buttons. */}
    {!s && notice && <div role="status">{notice.group === 'publishing' && <p className="settings-note">{notice.text}</p>}</div>}
    {s && <>
      <section className="integration-result" aria-labelledby={`${consequence}-sees`}>
        <h3 id={`${consequence}-sees`}>What the broker will receive</h3>
        <ul className="integration-notes mqtt-disclosure">{s.disclosure.map((line) => <li key={line}>{line}</li>)}</ul>
        {s.caveats.map((line) => <p key={line} className="settings-note">{line}</p>)}
      </section>
      <div className="integration-props">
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
          {s.status.last_error && s.status.state !== 'retrying' && <Row label="Last broker error"><span className="integration-value">{s.status.last_error}{s.status.last_error_at != null && ` (${seconds(s.status.last_error_at)})`}</span></Row>}
          {s.changed_at != null && <Row label="Last changed">{`${seconds(s.changed_at)}${s.changed_by ? ` by ${s.changed_by}` : ''}`}</Row>}
        </>}
      </div>
      {owner && mode === null && <div className="settings-actions" ref={actions}>
        {s.configured && <Button kind="primary" disabled={busy} onClick={() => begin(s.enabled ? 'off' : 'on')}>{s.enabled ? 'Turn publishing off' : 'Turn publishing on'}</Button>}
        {s.configured && <Button disabled={busy} onClick={() => void runTest(s.revision)}>{busy ? 'Testing…' : 'Test connection'}</Button>}
        <Button kind={s.configured ? undefined : 'primary'} disabled={busy} onClick={() => begin('edit')}>{s.configured ? 'Edit broker' : 'Set up a broker'}</Button>
        {s.configured && <Button disabled={busy} onClick={() => begin('remove')}>Remove broker</Button>}
        {s.configured && <Button disabled={busy} onClick={() => setRevision((value) => value + 1)}>Refresh</Button>}
      </div>}
      {owner && s.configured && mode === null && <p className="settings-note">{s.enabled
        ? 'Test connection connects with its own client identifier and sends one message to the test topic.'
        : 'Publishing is off, so Test connection only connects and disconnects: it sends no message.'}</p>}
      {/* Always present once settings are shown, so a notice is announced, directly under the buttons that caused it. */}
      <div role="status">{notice?.group === 'publishing' && <p className="settings-note">{notice.text}</p>}</div>
      {/* Always present, so a finished test is announced; a failure is an alert. */}
      <div role="status">{test && <section className="integration-result" aria-label="MQTT test result">
        <h3>{test.state === 'published' ? 'Broker login succeeded and one test message was published'
          : test.state === 'connected' ? 'Broker login succeeded. No MQTT message was published.' : 'Test failed'}</h3>
        <p className="settings-note">Checked {seconds(test.checked_at)}{test.topic && <> · <code>{test.topic}</code></>}</p>
        {test.error && <p role="alert" className="integration-error">{test.error}</p>}
      </section>}</div>
      {!discoveryMode && formNode}
      {s.configured && <section className="integration-result" aria-labelledby={`${consequence}-discovery`}>
        <h3 id={`${consequence}-discovery`}>Home Assistant discovery</h3>
        <p className="mqtt-state-line"><strong className="integration-state">{discoveryText(s)}</strong></p>
        <p className="settings-note">Discovery has its own switch, off by default even while publishing is on. It describes the topics above to Home Assistant, which {isDemo ? 'would' : 'can'} then add the controller and each router as a device. It adds no other data.</p>
        <ul className="integration-notes mqtt-disclosure">{s.discovery.disclosure.map((line) => <li key={line}>{line}</li>)}</ul>
        {s.discovery.caveats.map((line) => <p key={line} className="settings-note">{line}</p>)}
        {statusCollision(s.topic_prefix) && <p className="settings-note mqtt-warning">{statusCollision(s.topic_prefix)} Choose another topic prefix under Edit broker.</p>}
        <div className="integration-props">
          <Row label="Discovery prefix"><code className="integration-value">{s.discovery.prefix}</code>{s.discovery.prefix === s.discovery.default_prefix && <span className="settings-muted"> (Home Assistant’s default)</span>}</Row>
          <Row label="Discovery topic"><span className="integration-value"><code>{s.discovery.topic}</code> (retained)</span></Row>
        </div>
        {owner && mode === null && <div className="settings-actions" ref={discoveryActions}>
          <Button disabled={busy} onClick={() => begin(s.discovery.enabled ? 'discovery-off' : 'discovery-on')}>{s.discovery.enabled ? 'Turn discovery off' : 'Turn discovery on'}</Button>
          <Button disabled={busy} onClick={() => begin('discovery-prefix')}>Change discovery prefix</Button>
        </div>}
        <div role="status">{notice?.group === 'discovery' && <p className="settings-note">{notice.text}</p>}</div>
        {discoveryMode && formNode}
      </section>}
    </>}
    {!s && formNode}
  </Group>
}
