import { useEffect, useRef, useState } from 'react'
import { api, ApiError } from '../lib/api'
import { isDemo } from '../lib/mode'
import { decimal } from '../lib/format'
import type {
  AdoptResult,
  CompatibilityReport,
  DeviceFunction,
  Discovered,
  InspectResult,
  ManagementMode,
} from '../lib/api'
import { Button, Field, TextAreaField, Banner, Notice } from '../components/ui'
import { PropList, PropRow } from '../components/PropertyPanel'
import { Sheet } from '../components/Sheet'
import { Disclosure } from '../components/SettingsParts'
import type { DeviceRole } from '../lib/api'
import { Discover } from './Discover'
import './Adopt.css'

/** Kept in step with internal/model/role.go, which is where the rule lives:
 *  an unrecognised role is refused by the API rather than stored. */
const FUNCTIONS: {
  value: DeviceFunction
  label: string
  describe: string
}[] = [
  {
    value: 'gateway',
    label: 'Gateway',
    describe:
      'Manage routing, addressing, DHCP and firewall policy. Adopt this device first when it anchors the network.',
  },
  {
    value: 'ap',
    label: 'Access point',
    describe:
      'Manage radios and publish WLANs. This can be combined with Gateway and Switch.',
  },
  {
    value: 'switch',
    label: 'Switch',
    describe:
      'Record wired switching responsibility and visibility. Per-port or managed-VLAN control depends on the hardware and its existing bridge mode.',
  },
]

function primaryRole(functions: DeviceFunction[]): DeviceRole {
  if (functions.includes('gateway')) return 'gateway'
  if (functions.includes('ap')) return 'ap'
  return 'switch'
}

function discoveredFunctions(d: Discovered): DeviceFunction[] {
  const found: DeviceFunction[] = []
  if (d.signals.wireless || d.signals.radios > 0) found.push('ap')
  return found
}

/**
 * Bring a device under management.
 *
 * The form asks for the ROUTER's existing administrator credential, which the
 * controller uses only for read-only inspection and the one-time adoption
 * transaction, and never stores. Adoption creates its own scoped login and
 * keeps only that. The screen says so, because "type your router password into
 * this box" deserves an explanation rather than a tooltip.
 *
 * Adoption is synchronous and takes a few seconds: the capability probe samples
 * the survey twice on purpose, and the controller verifies the login it just
 * created before reporting success. A spinner with the actual steps beats a
 * progress bar that means nothing.
 */
export function Adopt({ onAdopted, onClose }: {
  onAdopted: () => void
  onClose?: () => void
}) {
  const [host, setHost] = useState('')
  const [name, setName] = useState('')
  const [username, setUsername] = useState('root')
  const [password, setPassword] = useState('')
  const [privateKey, setPrivateKey] = useState('')
  const [scheme, setScheme] = useState<'http' | 'https'>('http')
  const [port, setPort] = useState('')
  const [managementMode, setManagementMode] = useState<ManagementMode>('managed')
  // Manual entry defaults to the least invasive function. Discovery may add
  // only functions its pre-auth signals prove; switch port topology is not
  // visible until the credentialed probe, so Switch is never guessed here.
  const [functions, setFunctions] = useState<DeviceFunction[]>(['ap'])
  const [recommended, setRecommended] = useState<DeviceFunction[]>([])
  const [possibleGateway, setPossibleGateway] = useState(false)
  const [hasAdoptedDevice, setHasAdoptedDevice] = useState<boolean | null>(null)
  const [hasManagedGateway, setHasManagedGateway] = useState<boolean | null>(null)
  const [inspection, setInspection] = useState<InspectResult | null>(null)
  const [inspectBusy, setInspectBusy] = useState(false)
  const [inspectErr, setInspectErr] = useState('')
  const [routerChangesAccepted, setRouterChangesAccepted] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [result, setResult] = useState<AdoptResult | null>(null)
  const passwordRef = useRef<HTMLInputElement>(null)
  const inspectGeneration = useRef(0)

  useEffect(() => {
    let current = true
    api.devices()
      .then(({ devices }) => {
        if (!current) return
        setHasAdoptedDevice(devices.some((d) => d.adopted))
        setHasManagedGateway(devices.some((device) =>
          device.adopted &&
          (device.management_mode ?? 'managed') === 'managed' &&
          (device.functions?.includes('gateway') || device.role === 'gateway'),
        ))
      })
      // The server repeats this validation authoritatively. A failed roster
      // read must not turn the whole form into a dead end.
      .catch(() => {
        if (current) {
          setHasAdoptedDevice(null)
          setHasManagedGateway(null)
        }
      })
    return () => {
      current = false
    }
  }, [])

  useEffect(() => () => {
    inspectGeneration.current++
  }, [])

  const managedGatewayConflict = managementMode === 'managed' &&
    functions.includes('gateway') && hasManagedGateway === true
  const validPort = port === '' || (
    Number.isInteger(Number(port)) && Number(port) >= 1 && Number(port) <= 65535
  )

  function clearInspection() {
    inspectGeneration.current++
    setInspection(null)
    setInspectErr('')
    setInspectBusy(false)
    setRecommended([])
  }

  function toggleFunction(value: DeviceFunction) {
    setFunctions((current) =>
      current.includes(value)
        ? current.filter((f) => f !== value)
        : FUNCTIONS.map((f) => f.value).filter(
            (f) => f === value || current.includes(f),
          ),
    )
  }

  function pickDiscovered(h: string, candidate?: Discovered) {
    setHost(h)
    setRouterChangesAccepted(false)
    setErr('')
    clearInspection()
    setPossibleGateway(false)
    setPort('')
    if (candidate) {
      const discoveredScheme = candidate.scheme === 'https' ? 'https' : 'http'
      setScheme(discoveredScheme)
      const defaultPort = discoveredScheme === 'https' ? 443 : 80
      setPort(candidate.port && candidate.port !== defaultPort ? String(candidate.port) : '')
      const next = discoveredFunctions(candidate)
      setRecommended(next)
      // A WAN-named object or dnsmasq is a hint, not proof: an AP may retain
      // both while bridged. The credentialed inspection decides Gateway.
      setPossibleGateway(candidate.signals.gateway || candidate.signals.dhcp)
      if (next.length > 0) setFunctions(next)
    }
    passwordRef.current?.focus()
  }

  async function inspect() {
    if (!validPort) {
      setInspectErr('Enter a management port between 1 and 65535, or leave it blank for the protocol default.')
      return
    }
    const generation = ++inspectGeneration.current
    const request = { host, username, password, scheme, ...(port ? { port: Number(port) } : {}) }
    setInspectErr('')
    setInspectBusy(true)
    try {
      const found = await api.inspectDevice(request)
      if (generation !== inspectGeneration.current) return
      setInspection(found)
      setRecommended(found.functions_recommended ?? [])
      if (found.functions_recommended?.length > 0) {
        setFunctions(found.functions_recommended)
      }
    } catch (e) {
      if (generation !== inspectGeneration.current) return
      const detail = e instanceof ApiError ? e.message : String(e)
      setInspectErr(
        `Inspection did not complete: ${detail}. You can still adopt directly; adoption performs the full probe after creating its scoped access.`,
      )
    } finally {
      if (generation === inspectGeneration.current) setInspectBusy(false)
    }
  }

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setErr('')
    if (!validPort) {
      setErr('Enter a management port between 1 and 65535, or leave it blank for the protocol default.')
      return
    }
    if (!routerChangesAccepted) {
      setErr('Confirm the required, opt-in oonfeeWRT controller capability installation before adopting this device.')
      return
    }
    inspectGeneration.current++
    setInspectBusy(false)
    setBusy(true)
    try {
      const role = primaryRole(functions)
      const res = await api.adopt({
        host,
        name,
        username,
        password,
        ...(privateKey ? { private_key: privateKey } : {}),
        scheme,
        ...(port ? { port: Number(port) } : {}),
        functions,
        // Compatibility fallback for older rows/clients. The backend uses the
        // same precedence when it emits a single primary role.
        role,
        management_mode: managementMode,
        acknowledge_router_changes: true,
      })
      setResult(res)
      // The administrator credentials are gone from this component the moment
      // they are not needed. Neither is sent back by the API or persisted.
      setPassword('')
      setPrivateKey('')
      setRouterChangesAccepted(false)
      setHasAdoptedDevice(true)
      if (managementMode === 'managed' && functions.includes('gateway')) {
        setHasManagedGateway(true)
      }
      onAdopted()
    } catch (e) {
      setErr(e instanceof ApiError ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  function adoptAnother() {
    clearInspection()
    setHost('')
    setName('')
    setUsername('root')
    setPassword('')
    setPrivateKey('')
    setScheme('http')
    setPort('')
    setManagementMode('managed')
    setFunctions(['ap'])
    setPossibleGateway(false)
    setRouterChangesAccepted(false)
    setErr('')
    setResult(null)
  }

  const closeSheet = onClose ?? (() => {})

  if (result) {
    const mode = result.management_mode ?? managementMode
    return (
      <Sheet title="Adopt a device" view="result" onClose={closeSheet} footer={
        <>
          <Button onClick={adoptAnother}>Adopt another device</Button>
          <Button kind="primary" onClick={closeSheet}>Done</Button>
        </>
      }>
        <div className="adopt-sections adopt-result">
          <section className="adopt-section">
            <p className="adopt-result-line" role="status">
              <strong>{result.name}</strong> is now{' '}
              {mode === 'monitor_only' ? 'monitored' : 'managed'}.
              {' '}The controller created
              its own scoped login and installed the oonfeeWRT controller
              capability; the password and private key you supplied were not stored.
              {mode === 'monitor_only' && (
                <> It is excluded from desired-state Preview and Apply.</>
              )}
            </p>
            {result.warnings?.map((w) => (
              <div key={w} role="alert">
                <Banner tone="critical">{w}</Banner>
              </div>
            ))}
          </section>
          <section className="adopt-section">
            <h3 className="adopt-section-title">What the capability probe found</h3>
            <PropList>
              <PropRow label="Model">{result.model || '—'}</PropRow>
              <PropRow label="MAC">{result.mac}</PropRow>
              <PropRow label="Class">{result.class || '—'}</PropRow>
              <PropRow label="Firmware">{result.firmware || '—'}</PropRow>
              {result.functions && result.functions.length > 0 && (
                <PropRow label="Functions">{functionNames(result.functions)}</PropRow>
              )}
              <PropRow label="Management mode">{managementModeName(mode)}</PropRow>
            </PropList>
            <Findings title="Available" items={result.features} />
            {/* Not "missing": permission, inactive-interface, idle-counter, and
                driver-uncertainty outcomes all mean the probe could not prove a
                result. Each note carries the actual cause and remediation. */}
            <Findings
              title="Could not be determined"
              items={result.unobservable}
              note="These checks did not produce enough evidence. That can mean
                    unavailable permission, an inactive interface, idle counters,
                    or hardware/driver uncertainty. Nothing is inferred or
                    rendered; widen access only when the corresponding note names
                    a permission denial."
            />
            <Findings
              title="Driver quirks"
              items={result.quirks}
              note="Fields that are present and wrong. Metrics derived from them
                    are not shown anywhere."
            />
            {result.notes && result.notes.length > 0 && (
              <Findings title="Notes" items={result.notes} />
            )}
          </section>
        </div>
      </Sheet>
    )
  }

  const addressBlock = !host ? 'Enter the device address first.' : !username ? 'Enter the device username first.' : ''
  const adoptBlock = busy || functions.length === 0 ? ''
    : !host ? 'Enter the device address first.'
    : !username ? 'Enter the device username first.'
    : !validPort ? 'Fix the management port first.'
    : managedGatewayConflict ? 'Deselect Gateway or use Monitor only first.'
    : !routerChangesAccepted ? 'Confirm the controller access above first.'
    : ''

  return (
    <Sheet title="Adopt a device" view="form" onClose={closeSheet} closable={!busy}>
      <div className="adopt-sections">
        <section className="adopt-section">
          {isDemo && <p className="settings-readonly adopt-demo-note">
            The demo shows this form only for its layout. It cannot adopt anything, and its password and key fields are switched off.
          </p>}
          <p className="adopt-text">
            Connect OpenWrt hardware for managed configuration or read-only monitoring.
          </p>
          <Disclosure summary="How adoption works">
            <ol className="adopt-guide">
              <li>
                <strong>Connect and inspect</strong>
                <p>Use the device&apos;s existing administrator login. Inspection is read-only and helps identify its capabilities.</p>
              </li>
              <li>
                <strong>Choose its responsibility</strong>
                <p>Select managed configuration or monitoring, then choose the functions this device should provide.</p>
              </li>
              <li>
                <strong>Review and confirm</strong>
                <p>Adoption creates scoped controller access. Network changes require a separate Preview and Apply.</p>
              </li>
            </ol>
          </Disclosure>
        </section>

        {/* Discovery complements direct entry, including when a container cannot
          see the LAN. Keep both paths available without requiring a scan. */}
        <Discover onPick={pickDiscovered} />

        <form id="adopt-form" onSubmit={submit} className="adopt-form">
          <section className="adopt-section">
            <h3 className="adopt-section-title">Connect to the device</h3>
            <p className="adopt-text">
              {isDemo
                ? 'In the demo this form is a sample: it shows where the address and login go on a real controller, and nothing typed here goes anywhere.'
                : 'Enter the OpenWrt device address and its existing administrator login. The controller uses these credentials only for inspection and this adoption attempt; it never stores them.'}
            </p>
            <Field
              label="Address"
              placeholder={isDemo ? '192.0.2.1' : '192.168.1.1'}
              value={host}
              onChange={(e) => {
                setHost(e.target.value)
                setRouterChangesAccepted(false)
                clearInspection()
                setPossibleGateway(false)
              }}
            />
            <Field
              label="Name (optional)"
              placeholder="taken from the device model if left blank"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <fieldset className="adopt-choices adopt-inline">
              <legend>Protocol</legend>
              {(['http', 'https'] as const).map((s) => (
                <label key={s} className="adopt-choice">
                  <input
                    type="radio"
                    name="adopt-scheme"
                    value={s}
                    checked={scheme === s}
                    onChange={() => {
                      setScheme(s)
                      setRouterChangesAccepted(false)
                      clearInspection()
                    }}
                  />
                  <span className="adopt-choice-name">{s}</span>
                </label>
              ))}
            </fieldset>
            <div>
              <Field
                label="Management port (optional)"
                type="number"
                min={1}
                max={65535}
                step={1}
                placeholder={scheme === 'https' ? '443' : '80'}
                value={port}
                aria-invalid={!validPort}
                aria-describedby="adopt-port-help"
                onChange={(e) => {
                  setPort(e.target.value)
                  setRouterChangesAccepted(false)
                  clearInspection()
                }}
              />
              <div id="adopt-port-help" className="adopt-help">
                {validPort
                  ? 'Leave blank to use the protocol default.'
                  : 'Enter a whole number from 1 to 65535.'}
              </div>
            </div>
            <Field
              label="Device username"
              value={username}
              autoComplete="off"
              disabled={isDemo}
              onChange={(e) => {
                setUsername(e.target.value)
                clearInspection()
              }}
            />
            <Field
              label="Device password (for ubus)"
              type="password"
              ref={passwordRef}
              value={password}
              autoComplete="off"
              onChange={(e) => {
                setPassword(e.target.value)
                clearInspection()
              }}
            />
            <div className="adopt-action">
              <Button
                type="button"
                onClick={inspect}
                aria-describedby="adopt-inspect-note"
                disabled={isDemo || inspectBusy || busy || !host || !username || !validPort}
              >
                {inspectBusy ? 'Inspecting…' : 'Inspect capabilities'}
              </Button>
              <p id="adopt-inspect-note" className="adopt-help">
                Recommended before adoption. Uses read-only ubus calls and creates
                no account or configuration on the router.
                {addressBlock && !inspectBusy && !busy && <> {addressBlock}</>}
              </p>
            </div>
            {inspectErr && <Banner>{inspectErr}</Banner>}
            {inspection && <Inspection result={inspection} />}
          </section>

          <section className="adopt-section">
            <h3 className="adopt-section-title">Choose how to use it</h3>
            <fieldset className="adopt-choices">
              <legend>Management mode</legend>
              {([
                {
                  value: 'managed' as const,
                  label: 'Managed',
                  description: 'Include this device in the site model and allow separately reviewed Preview and Apply operations to configure it.',
                },
                {
                  value: 'monitor_only' as const,
                  label: 'Monitor only',
                  description: 'Collect health, inventory and topology evidence, but never include this device in desired-state Preview or Apply.',
                },
              ]).map((choice) => (
                <label key={choice.value} className="adopt-choice">
                  <input
                    type="radio"
                    name="management-mode"
                    value={choice.value}
                    checked={managementMode === choice.value}
                    onChange={() => setManagementMode(choice.value)}
                  />
                  <span>
                    <span className="adopt-choice-name">{choice.label}</span>
                    <span className="adopt-choice-text">{choice.description}</span>
                  </span>
                </label>
              ))}
            </fieldset>

            {managementMode === 'monitor_only' && (
              <Notice
                component="Routed monitoring scope"
                summary="The controller must directly reach this management address; multi-site and NAT traversal are not provided."
                details="A monitor-only router may live on another routed subnet and may be labelled Gateway for truthful topology and inventory. It does not become the managed routing anchor and cannot be targeted by Preview or Apply."
              />
            )}

            {managementMode === 'monitor_only' && functions.includes('gateway') && hasManagedGateway === false && (
              <Banner tone="warning">
                This monitor-only Gateway will not become the site&apos;s managed routing anchor.
                Adopt one Gateway in Managed mode before expecting network policy Preview or Apply.
              </Banner>
            )}

            {hasAdoptedDevice === false && managementMode === 'managed' && (
              <Banner
                tone={
                  inspection?.functions_recommended.includes('gateway') ||
                    (!inspection && possibleGateway)
                    ? 'accent'
                    : 'warning'
                }
              >
                <strong>
                  {inspection?.functions_recommended.includes('gateway')
                    ? 'Gateway confirmed — adopt it first.'
                    : !inspection && possibleGateway
                      ? 'Possible gateway found — inspect it first.'
                      : 'Starting a new device ecosystem?'}
                </strong>{' '}
                {inspection?.functions_recommended.includes('gateway')
                  ? 'The authenticated probe measured its routing role. Make it the routing anchor for devices adopted afterward.'
                  : !inspection && possibleGateway
                    ? 'The unauthenticated scan saw a WAN-named interface or DHCP service. If inspection confirms Gateway, adopt it before the devices behind it.'
                    : 'Adopt the router that provides DHCP and routing first and select Gateway. AP-only is still valid when the gateway is intentionally managed elsewhere.'}
              </Banner>
            )}
            {managedGatewayConflict && (
              <Banner tone="warning">
                This site already has a managed Gateway. Deselect Gateway or use
                Monitor only; oonfeeWRT permits one configuration-managing Gateway.
              </Banner>
            )}
            <fieldset className="adopt-choices">
              <legend>Device functions</legend>
              {FUNCTIONS.map((item) => {
                const isRecommended = recommended.includes(item.value)
                const isAvailable = inspection?.functions_supported.includes(item.value)
                const isUnknown = inspection?.functions_unknown?.includes(item.value)
                return (
                  <label key={item.value} className="adopt-choice">
                    <input
                      type="checkbox"
                      checked={functions.includes(item.value)}
                      onChange={() => toggleFunction(item.value)}
                    />
                    <span>
                      <span className="adopt-choice-name">
                        {item.label}
                        {isRecommended && <span className="adopt-choice-flag"> · recommended</span>}
                        {!isRecommended && !isUnknown && isAvailable && <span className="adopt-choice-flag"> · available</span>}
                        {!isRecommended && isUnknown && <span className="adopt-choice-flag"> · not observable</span>}
                      </span>
                      <span className="adopt-choice-text">{item.describe}</span>
                    </span>
                  </label>
                )
              })}
              <p className="adopt-help">
                Select every function this device should perform. Switch records
                wired responsibility and visibility; it does not promise per-port
                configuration. Unknown evidence is never treated as absent.
              </p>
            </fieldset>
          </section>

          <section className="adopt-section">
            <h3 className="adopt-section-title">Review access and adopt</h3>
            <div>
              <TextAreaField
                label="SSH private key (optional)"
                secret
                value={privateKey}
                autoComplete="off"
                spellCheck={false}
                placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                onChange={(e) => setPrivateKey(e.target.value)}
              />
              <p className="adopt-help">
                The ubus sign-in still uses the password; the SSH key does not
                replace it. Leave the key blank when Dropbear accepts password
                authentication, including a passwordless lab router. Supply it when
                SSH password authentication is disabled. The key is used only for
                the one-time SSH bootstrap. Neither credential is stored.
              </p>
            </div>

            <div className="adopt-consent" role="group" aria-label="Controller access">
              <label className="adopt-consent-choice">
                <input
                  type="checkbox"
                  checked={routerChangesAccepted}
                  aria-describedby="adopt-access-summary"
                  onChange={(e) => setRouterChangesAccepted(e.target.checked)}
                />
                <strong>Install the oonfeeWRT controller access payload?</strong>
              </label>
              <p id="adopt-access-summary" className="adopt-consent-summary">
                Adds a dedicated login and permissions file—no packages or firmware.
                Network changes still require Preview and Apply.
              </p>
              <details className="adopt-consent-details">
                <summary>View access details</summary>
                <div className="adopt-consent-detail-body">
                  <p>
                    Adoption adds one scoped rpcd ACL file and login. It installs no
                    package, binary, daemon, service, or firmware. Leaving this
                    acknowledgement unchecked or cancelling leaves the router unchanged
                    and keeps Adopt unavailable.
                  </p>
                  <strong>Exact adoption changes</strong>
                  <ul>
                    <li>
                      Writes <code>/usr/share/rpcd/acl.d/oonfeewrt.json</code> and creates
                      the scoped <code>rpcd.oonfeewrt</code> login.
                    </li>
                    <li>
                      Registers the ACL in <code>/etc/sysupgrade.conf</code> so firmware
                      upgrades that keep settings preserve controller access.
                    </li>
                    <li>
                      Grants read access for supported inventory, topology, radio/scan,
                      OpenWrt log, and fixed-target <code>1.1.1.1</code> ICMP observations.
                    </li>
                    <li>
                      Grants writes only for controller-owned network, wireless, firewall,
                      and DHCP sections after a separate Preview and acknowledged Apply.
                    </li>
                    <li>
                      Allows runtime 802.11k neighbour-list updates on managed WLANs that
                      request them. It cannot disconnect or steer clients.
                    </li>
                    <li>
                      Adoption itself does not change network, WLAN, firewall, or DHCP
                      settings. Those changes require Preview and Apply later.
                    </li>
                  </ul>
                  <p>
                    Rollback asks for the device administrator login again, removes only
                    this ACL file and scoped login, and leaves controller-managed network
                    configuration for a separately reviewed rollback.
                  </p>
                </div>
              </details>
            </div>

            {err && <div role="alert"><Banner tone="critical">{err}</Banner></div>}

            <div className="adopt-action">
              <Button
                type="submit"
                kind="primary"
                aria-describedby={adoptBlock ? 'adopt-submit-reason' : undefined}
                disabled={
                  isDemo || busy || !host || !username || !validPort || functions.length === 0 ||
                  !routerChangesAccepted || managedGatewayConflict
                }
              >
                {busy ? 'Probing and adopting…' : 'Adopt'}
              </Button>
              {adoptBlock && <p id="adopt-submit-reason" className="adopt-help">{adoptBlock}</p>}
              {functions.length === 0 && (
                <div role="alert" className="adopt-help adopt-alert">
                  Select at least one device function.
                </div>
              )}
              {busy && (
                <p className="adopt-help">
                  Installing and verifying the controller capability:
                  writing the rpcd ACL JSON file, creating the scoped login, then
                  probing capabilities. A few seconds — the survey is deliberately
                  sampled twice.
                </p>
              )}
            </div>
          </section>
        </form>
      </div>
    </Sheet>
  )
}

function Inspection({ result }: { result: InspectResult }) {
  return (
    <div role="status" aria-live="polite" className="adopt-inspection">
      <strong>Read-only inspection complete</strong>
      <PropList>
        <PropRow label="Model">{result.model || '—'}</PropRow>
        <PropRow label="Firmware">{result.firmware || '—'}</PropRow>
        <PropRow label="Radios">
          {result.radio_count ?? 'Unknown — radio inventory was not observable'}
        </PropRow>
        <PropRow label="LAN layout observed">{lanLayoutText(result)}</PropRow>
        <PropRow label="WAN port observed">{result.wan_port || 'None'}</PropRow>
        <PropRow label="Active WAN default route">
          {evidenceText(
            result.gateway_evidence.active_wan_default_route,
            'Observed — Gateway recommendation evidence',
            'Not observed',
          )}
        </PropRow>
        <PropRow label="LAN DHCP server">
          {evidenceText(
            result.gateway_evidence.lan_dhcp_enabled,
            'Enabled — Gateway recommendation evidence',
            'Not enabled',
          )}
        </PropRow>
        <PropRow label="Switch capability">{switchModeText(result.switch_mode)}</PropRow>
        <PropRow label="Recommended">
          {functionNames(result.functions_recommended) || 'None automatically'}
        </PropRow>
      </PropList>
      {result.functions_unknown && result.functions_unknown.length > 0 && (
        <p className="adopt-help">
          Could not determine: {functionNames(result.functions_unknown)}. You can
          still select those functions when you know the device should provide them.
        </p>
      )}
      {result.notes?.map((note) => (
        <p key={note} className="adopt-help">{note}</p>
      ))}
      {result.unobservable && result.unobservable.length > 0 && (
        <Disclosure summary="Inspection limits">
          <ul>
            {result.unobservable.map((item) => <li key={item}>{item}</li>)}
          </ul>
        </Disclosure>
      )}
      {result.compatibility_report ? (
        <div className="adopt-action">
          <Button
            type="button"
            onClick={() => downloadCompatibilityReport(result.compatibility_report!)}
          >
            Export sanitized compatibility report
          </Button>
          <p className="adopt-help">
            Downloads hardware, firmware, port, radio, and capability evidence.
            Excludes the address, MAC, credentials, network configuration, clients,
            timestamps, and free-text probe notes.
          </p>
        </div>
      ) : (
        <p className="adopt-help">
          A sanitized compatibility report is unavailable for this inspection.
        </p>
      )}
    </div>
  )
}

function downloadCompatibilityReport(report: CompatibilityReport) {
  const blob = new Blob([compatibilityReportJSON(report)], {
    type: 'application/json;charset=utf-8',
  })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = 'oonfeewrt-compatibility-report.json'
  document.body.appendChild(link)
  try {
    link.click()
  } finally {
    link.remove()
    window.setTimeout(() => URL.revokeObjectURL(url), 0)
  }
}

function compatibilityReportJSON(report: CompatibilityReport): string {
  return `${JSON.stringify(report, null, 2)}\n`
}

function functionNames(functions: DeviceFunction[]): string {
  return functions
    .map((value) => FUNCTIONS.find((item) => item.value === value)?.label ?? value)
    .join(', ')
}

function managementModeName(mode: ManagementMode): string {
  return mode === 'monitor_only' ? 'Monitor only' : 'Managed'
}

function lanLayoutText(result: InspectResult): string {
  if (result.lan_ports.length > 0) {
    return `${decimal(result.lan_ports.length)} switch ports: ${result.lan_ports.join(', ')}`
  }
  if (!result.lan_device) return 'Unknown — board did not report a LAN layout'
  switch (result.switch_mode) {
    case 'observe-only':
      return `LAN device: ${result.lan_device} (legacy switch ports observed separately)`
    case 'dsa-conditional':
      return `LAN bridge: ${result.lan_device} (named switch ports unavailable)`
    case 'unknown':
      return `LAN device: ${result.lan_device} (switch layout unknown)`
    default:
      return `Single interface: ${result.lan_device} (no separate switch)`
  }
}

function evidenceText(value: boolean | null, yes: string, no: string): string {
  if (value === true) return yes
  if (value === false) return no
  return 'Unknown — inspection could not determine this'
}

function switchModeText(mode: InspectResult['switch_mode']): string {
  switch (mode) {
    case 'dsa-conditional':
      return 'DSA detected — managed VLAN carriage requires an existing VLAN-aware LAN bridge'
    case 'observe-only':
      return 'Observe only — port/FDB telemetry; no per-port or managed-VLAN configuration'
    case 'none':
      return 'No switch capability observed'
    default:
      return 'Unknown — switching evidence could not be determined'
  }
}

function Findings({
  title,
  items,
  note,
}: {
  title: string
  items?: string[]
  note?: string
}) {
  if (!items || items.length === 0) return null
  return (
    <div className="adopt-findings">
      <h4>{title}</h4>
      <ul>
        {items.map((f) => (
          <li key={f}>{f}</li>
        ))}
      </ul>
      {note && <p className="adopt-help">{note}</p>}
    </div>
  )
}
