import { useEffect, useRef, useState } from 'react'
import { api } from '../../lib/api'
import type { Dashboard, Device, DeviceFunction } from '../../lib/api'
import { Banner, Button, Field, PageHeader, Status } from '../../components/ui'
import { decimal } from '../../lib/format'
import { Age } from '../../components/Quantity'
import { focusPageHeading } from '../../lib/pageHeading'
import { invalidGatewayReasons, invalidGateways, missingWAN } from '../../lib/dashboardFacts'
import { DeviceDetailPanel } from '../Devices'
import './clean.css'

const REFRESH_MS = 30_000
// Online wireless clients, every network. The scope filter is left out on
// purpose: the real server compares it literally (there is no "all" value), so
// omitting it is the only widest setting both the controller and the demo
// accept. 500 is the controller's default page; the count is shown only when
// the page turns out to hold the whole set.
const CLIENT_QUERY = { limit: 500, offset: 0, presence: 'online', connection: 'wireless', scope: '' }

/** Older inventory rows carry one role. Same mapping as the Full screen. */
function deviceFunctions(device: Pick<Device, 'functions' | 'role'>): DeviceFunction[] {
  if (device.functions !== undefined) return device.functions
  if (device.role === 'gateway') return ['gateway', 'ap', 'switch']
  if (device.role === 'ap') return ['ap', 'switch']
  if (device.role === 'switch') return ['switch']
  return []
}

function functionNames(functions: DeviceFunction[]): string {
  if (functions.length === 0) return 'None — invalid record'
  const labels: Record<DeviceFunction, string> = { gateway: 'Gateway', ap: 'AP', switch: 'Switch' }
  return functions.map((item) => labels[item]).join(' · ')
}

const STATUSES = ['online', 'offline', 'pending', 'unknown'] as const

/** Dashboard-reported gateway problems for one device, by device id. */
interface GatewayFacts {
  name: string
  noWANRoute: boolean
  invalidReasons: string[]
}

/** The same missingWAN/invalidGateways rules the dashboard counts, keyed by
 *  device id so this list and the dashboard's "Needs attention" never differ. */
function gatewayFacts(uplinks: Dashboard['gateway_uplinks'] | null | undefined): Map<number, GatewayFacts> {
  const facts = new Map<number, GatewayFacts>()
  const entry = (id: number, name: string) => {
    let found = facts.get(id)
    if (!found) facts.set(id, found = { name, noWANRoute: false, invalidReasons: [] })
    return found
  }
  for (const gateway of missingWAN(uplinks)) entry(gateway.device_id, gateway.name).noWANRoute = true
  for (const gateway of invalidGateways(uplinks)) entry(gateway.device_id, gateway.name).invalidReasons.push(...invalidGatewayReasons([gateway]))
  return facts
}

function needsAttention(device: Device, facts: GatewayFacts | undefined): boolean {
  return device.status !== 'online' || Boolean(device.management_mode_error) || facts !== undefined
}

/**
 * The Clean view of Devices: the same inventory as the Full screen with one
 * compact row per device and the problems listed first. Rows open the very same
 * detail panel, mounted only while open, so its live focus lease is held only
 * while someone is looking at a device.
 */
export function CleanDevices({
  devices,
  devicesLoaded = true,
  devicesError = '',
  onAdopt,
  onChanged,
  uplinks,
  openDeviceID = null,
  onOpenDeviceHandled,
}: {
  devices: Device[]
  devicesLoaded?: boolean
  devicesError?: string
  onAdopt?: () => void
  onChanged?: () => void
  /** Dashboard gateway rows; absent keeps the list to the inventory alone. */
  uplinks?: Dashboard['gateway_uplinks'] | null
  /** A request from outside (the command palette) to open one device's panel. */
  openDeviceID?: number | null
  /** Called once when `openDeviceID` has been taken, so the caller can clear it. */
  onOpenDeviceHandled?: () => void
}) {
  const [openID, setOpenID] = useState<number | null>(() => typeof openDeviceID === 'number' ? openDeviceID : null)
  const [search, setSearch] = useState('')
  // Wireless clients per device id, or null whenever the count is not known:
  // not loaded yet, failed, or the page did not cover every online wireless client.
  const [wireless, setWireless] = useState<Map<number, number> | null>(null)
  const opener = useRef<HTMLElement | null>(null)
  // Row buttons by device id (a device can be listed twice; either will do), the
  // panel shown last, and the request already taken, for focus and once-only.
  const rows = useRef(new Map<number, HTMLElement>())
  const pageRef = useRef<HTMLDivElement>(null)
  const shown = useRef<number | null>(null)
  const takenRequest = useRef<number | null>(null)
  const handled = useRef(onOpenDeviceHandled)
  handled.current = onOpenDeviceHandled
  const started = useRef(0)
  const applied = useRef(0)

  useEffect(() => {
    // `cancelled` belongs to this effect run alone, so nothing a cleaned-up run
    // requested is applied (StrictMode mounts, cleans up and mounts again).
    let cancelled = false
    // A response is used only when it is newer than the newest one already
    // used, so a slow older request never replaces a newer count.
    const load = async () => {
      const generation = ++started.current
      let next: Map<number, number> | null = null
      try {
        const result = await api.clients(CLIENT_QUERY)
        const rows = result.clients ?? []
        if (rows.length === result.total) {
          next = new Map()
          for (const row of rows) {
            if (row.device_id === undefined || row.association_ambiguous) continue
            next.set(row.device_id, (next.get(row.device_id) ?? 0) + 1)
          }
        }
      } catch {
        next = null
      }
      if (cancelled || generation <= applied.current) return
      applied.current = generation
      setWireless(next)
    }
    void load()
    const timer = setInterval(() => void load(), REFRESH_MS)
    return () => {
      clearInterval(timer)
      cancelled = true
    }
  }, [])

  // Hand focus back to the row that opened the panel once it has closed. The
  // panel restores focus itself only when the browser focused the row on click,
  // which not every browser does for buttons.
  useEffect(() => {
    if (openID !== null) { shown.current = openID; return }
    const row = opener.current
    opener.current = null
    const was = shown.current
    shown.current = null
    if (row?.isConnected) { row.focus(); return }
    // Opened by a request, or the opener row is gone: never leave focus on
    // <body>. The device's own row if listed, else the page heading.
    if (was === null) return
    const active = document.activeElement
    if (active && active !== document.body && active.isConnected) return
    const own = rows.current.get(was)
    if (own?.isConnected) { own.focus(); return }
    focusPageHeading()
  }, [openID])

  // The panel is already present on the first render when the request is set
  // at mount; this takes a request once, including a later change, and reports it.
  useEffect(() => {
    if (typeof openDeviceID !== 'number') { takenRequest.current = null; return }
    if (takenRequest.current === openDeviceID) return
    takenRequest.current = openDeviceID
    opener.current = null
    setOpenID(openDeviceID)
    handled.current?.()
  }, [openDeviceID])

  const term = search.trim().toLocaleLowerCase()
  const matches = devices.filter((device) => !term
    || [device.name, device.mac, device.host].some((value) => (value ?? '').toLocaleLowerCase().includes(term)))
  const gateways = gatewayFacts(uplinks)
  const attention = matches.filter((device) => needsAttention(device, gateways.get(device.id)))
  // A gateway the dashboard reports on that the inventory does not list has no
  // device row to flag. It is still shown, so a dashboard item never leads to a
  // screen that says nothing is wrong.
  const unlisted = [...gateways].filter(([id, facts]) => !devices.some((device) => device.id === id)
    && (!term || facts.name.toLocaleLowerCase().includes(term)))
  const attentionCount = attention.length + unlisted.length
  const unlistedRow = ([id, facts]: [number, GatewayFacts]) => (
    <li className="clean-item" key={`gateway:${id}`}>
      <div className="clean-row">
        <span className="clean-row-main">
          <span className="clean-row-status"><Status value="unknown" /></span>{' '}
          <strong className="clean-row-name">{facts.name || `Device ${id}`}</strong>{' '}
          {facts.noWANRoute && <span className="clean-flag">No active WAN route</span>}{' '}
          {facts.invalidReasons.length > 0 && <span className="clean-flag" title={facts.invalidReasons.join('; ')}>Invalid gateway configuration</span>}
        </span>{' '}
        <span className="clean-row-meta"><span>Reported by the dashboard; not in this device inventory</span></span>
      </div>
    </li>
  )

  const open = (device: Device, row: HTMLElement) => {
    opener.current = row
    setOpenID(device.id)
  }

  const row = (device: Device) => {
    const clients = wireless?.get(device.id) ?? 0
    const facts = gateways.get(device.id)
    // One flag per distinct reason: an uplink that only repeats the device's
    // own management-mode error adds nothing.
    const invalidGateway = facts !== undefined && facts.invalidReasons.length > 0 &&
      !facts.invalidReasons.every((reason) => reason === device.management_mode_error)
    return (
      <li className="clean-item" key={device.id}>
        <button type="button" className="clean-row clean-row-nav" onClick={(event) => open(device, event.currentTarget)}
          ref={(el) => { if (el) rows.current.set(device.id, el); else rows.current.delete(device.id) }}>
          <span className="clean-row-main">
            <span className="clean-row-status"><Status value={device.status ?? 'unknown'} /></span>{' '}
            <strong className="clean-row-name">{device.name || device.mac}</strong>{' '}
            {device.management_mode_error && <span className="clean-flag" title={device.management_mode_error}>Invalid management mode</span>}{' '}
            {facts?.noWANRoute && <span className="clean-flag">No active WAN route</span>}{' '}
            {invalidGateway && <span className="clean-flag" title={facts.invalidReasons.join('; ')}>Invalid gateway configuration</span>}
          </span>{' '}
          <span className="clean-row-meta">
            <span data-col="functions">{functionNames(deviceFunctions(device))}</span>{' '}
            {device.firmware && <><span data-col="firmware">{device.firmware}</span>{' '}</>}
            {clients >= 1 && <><span data-col="clients">{clients} wireless client{clients === 1 ? '' : 's'}</span>{' '}</>}
            <span data-col="seen">{device.last_seen ? <Age seconds={device.last_seen} prefix="Seen " /> : 'Not polled yet'}</span>
          </span>
        </button>
      </li>
    )
  }

  const unavailable = !devicesLoaded && devicesError !== ''
  const loading = !devicesLoaded && devicesError === ''
  const emptyInventory = devicesLoaded && devices.length === 0

  return (
    <div ref={pageRef} className="clean-page clean-devices">
      <PageHeader
        purpose="Which devices need attention, and the full inventory."
        actions={onAdopt && <Button onClick={onAdopt}>Adopt a device</Button>}
      />
      <p className="clean-counts" aria-label="Device status counts">
        {STATUSES.map((status) => (
          <span className="clean-count" key={status}>
            <Status value={status} />{' '}
            <span className="num">{devicesLoaded ? devices.filter((d) => d.status === status).length : '—'}</span>{' '}
          </span>
        ))}
      </p>
      {devicesError && devicesLoaded && <Banner tone="warning">Showing the last successful inventory. {devicesError}</Banner>}
      {unavailable && <Banner tone="critical">Device inventory is unavailable. Retry when the controller is reachable. {devicesError}</Banner>}
      {loading && <p className="clean-empty" role="status">Loading devices…</p>}
      {devicesLoaded && (
        <>
          <div className="clean-toolbar">
            <Field
              label="Search devices"
              type="search"
              value={search}
              placeholder="Name, MAC, or address…"
              onChange={(event) => setSearch(event.target.value)}
            />
          </div>
          {(unlisted.length > 0 || (!emptyInventory && matches.length > 0)) && (
            <section className="clean-section" aria-labelledby="clean-devices-attention">
              <h2 id="clean-devices-attention">Needs attention ({attentionCount})</h2>
              {attentionCount === 0
                ? <p className="clean-empty">Nothing needs attention.</p>
                : <ul className="clean-list" data-columns="devices">{attention.map(row)}{unlisted.map(unlistedRow)}</ul>}
            </section>
          )}
          {emptyInventory ? (
            <p className="clean-empty">
              {devicesError
                ? 'No devices were present in the last successful inventory.'
                : 'No devices yet. Adopt one to get started.'}
            </p>
          ) : matches.length === 0 ? (
            <p className="clean-empty">No devices match your search.</p>
          ) : (
            <section className="clean-section" aria-labelledby="clean-devices-all">
              <h2 id="clean-devices-all">All devices ({decimal(matches.length)})</h2>
              <ul className="clean-list" data-columns="devices">{matches.map(row)}</ul>
            </section>
          )}
        </>
      )}
      {openID !== null && (
        <DeviceDetailPanel
          id={openID}
          onClose={() => setOpenID(null)}
          onChanged={() => onChanged?.()}
          onRemoved={() => {
            setOpenID(null)
            onChanged?.()
          }}
        />
      )}
    </div>
  )
}
