import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, Ref } from 'react'
import { api, ApiError } from '../lib/api'
import type { Point, PortFault, PortSettingInput, Series, SwitchPort, SwitchPortsResult } from '../lib/api'
import { dateTime, decimal, linkSpeed, linkSpeedShort, percent, rate, volume } from '../lib/format'
import { Banner, Button, Unknown } from '../components/ui'
import { Age } from '../components/Quantity'
import { Trend } from '../components/Trend'
import { alignChartPoints, TimeChart } from '../components/Chart'
import type { TimeChartPoint } from '../components/Chart'
import { RangeControl } from '../components/RangeControl'
import type { RangeOption } from '../components/RangeControl'
import './SwitchPorts.css'

/**
 * A switch drawn as its ports (design direction 4.7, D17): a schematic front panel in the order the controller holds
 * (name order unless the owner set one), drawn by link state only, a legend of the states present, chips, and a table.
 * Nothing here reads a router: the controller answers from the reads its polls already took.
 */

type Link = SwitchPort['link']
const LINK_WORD: Record<Link, string> = { up: 'Link up', down: 'No link', disabled: 'Disabled', unknown: 'Unknown' }
const LINK_ORDER: Link[] = ['up', 'down', 'disabled', 'unknown']
/** Full width at /devices/<id>/ports: the same view with room for a long front panel and an unfolded table. */
export function SwitchPortsPage({ deviceID, deviceName, canOrder, canSetAlerts, onBack }: {
  deviceID: number
  /** From the device list; absent while it loads or when no device has the id. */
  deviceName?: string
  canOrder: boolean
  /** The owner: may set a port's alert settings (saved on the controller only). */
  canSetAlerts: boolean
  /** Back to the device's panel on its Ports tab. */
  onBack: () => void
}) {
  const back = `/devices?open=${deviceID}&tab=ports`
  return (
    <div className="ports-page">
      <div className="ports-page-head">
        <a className="ports-page-back" href={back} onClick={(event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
          event.preventDefault()
          onBack()
        }}>Back to {deviceName ?? 'the device'}</a>
        <h2>{deviceName ? `${deviceName}: ports` : 'Ports'}</h2>
      </div>
      <SwitchPortsView deviceID={deviceID} full canOrder={canOrder} canSetAlerts={canSetAlerts} />
    </div>
  )
}

/** The ports are read every five minutes; the view asks the controller again each minute while it is shown. */
const REFRESH_MS = 60_000

function portLabel(port: SwitchPort) {
  const speed = port.link === 'up' ? `, ${speedWords(port)}` : ''
  const faults = port.faults.length ? `, fault: ${port.faults.map(faultWords).join('; ')}` : ''
  return `${port.name}${port.wan ? ' (WAN)' : ''}${port.upstream ? ', towards the internet' : ''}, ${LINK_WORD[port.link].toLowerCase()}${speed}${faults}`
}

/** A port rule the port is past now, in words, with what its alert is doing: only a pending rule is timing a hold. */
function faultWords(fault: PortFault) {
  const state = fault.rule_state === 'firing' ? ' (alert firing)'
    : fault.rule_state === 'pending' ? ' (within the rule\u2019s sustained time)'
    : fault.rule_state === 'unknown' ? ' (rule awaiting evidence)' : ''
  return `${fault.rule_name}: ${fault.text}${state}`
}

/** An up port's speed and duplex in words: "1 Gbps full duplex", "speed unknown, half duplex". */
function speedWords(port: SwitchPort) {
  const speed = port.speed_mbps != null ? linkSpeed(port.speed_mbps) : 'speed unknown'
  const duplex = port.duplex ? `${port.duplex} duplex` : 'duplex unknown'
  return port.speed_mbps != null ? `${speed} ${duplex}` : `${speed}, ${duplex}`
}

/** Seconds on a monotonic clock: a change to the system clock cannot stretch or cut a reading's life. */
const monotonic = () => performance.now() / 1000

/**
 * A held result no newer answer has replaced. Each known port carries how long its state stays fresh as of the
 * controller's answer (`fresh_for_seconds`, a duration, so no clock difference matters); once that much time has passed
 * here, on a monotonic clock, the port is shown as unknown, whether the controller has stopped answering or a request
 * is still outstanding. It errs early by the answer's time in transit, never late.
 */
function expireRetained(result: SwitchPortsResult, receivedAt: number, now: number): SwitchPortsResult {
  const held = now - receivedAt
  const expired = (p: SwitchPort) => p.link !== 'unknown' && p.fresh_for_seconds != null && held > p.fresh_for_seconds
  if (!result.ports.some(expired)) return result
  return {
    ...result,
    state: 'stale',
    reason: 'The controller has not given a newer reading, and the last one is too old to show these ports as known.',
    ports: result.ports.map((p) => expired(p)
      ? { ...p, link: 'unknown', link_reason: 'This reading is too old to rely on.', fresh_for_seconds: undefined, rx_rate: null, tx_rate: null,
          speed_mbps: null, duplex: null, speed_reason: undefined, faults: [], transitions: null }
      : p),
  }
}

export function SwitchPortsView({ deviceID, full = false, canOrder = false, canSetAlerts = false, onOpenFull }: {
  deviceID: number
  /** Full width at /devices/<id>/ports rather than the 440 px panel tab. */
  full?: boolean
  /** Admin or owner: may set the port order (saved on the controller only). */
  canOrder?: boolean
  /** The owner: may set a port's alert settings (saved on the controller only). */
  canSetAlerts?: boolean
  /** Opens the full-width view; absent on the full-width view itself. */
  onOpenFull?: () => void
}) {
  const [result, setResult] = useState<SwitchPortsResult | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [selected, setSelected] = useState<string | null>(null)
  const [hovered, setHovered] = useState<string | null>(null)
  const [active, setActive] = useState<string | null>(null)
  const [filter, setFilter] = useState<Link | null>(null)
  const [editing, setEditing] = useState(false)
  const [announce, setAnnounce] = useState('')
  // The reading ages whether or not a request is outstanding: past its limit no port is shown as known.
  const [now, setNow] = useState(monotonic)
  const [receivedAt, setReceivedAt] = useState(monotonic)
  const generation = useRef(0)
  const editButton = useRef<HTMLButtonElement>(null)
  const chart = useRef<HTMLElement>(null)

  /** Resolves true when this request's answer was taken. */
  const load = useCallback((signal?: AbortSignal): Promise<boolean> => {
    const mine = ++generation.current
    return api.switchPorts(deviceID, signal).then((next) => {
      if (mine !== generation.current) return false
      const at = monotonic()
      setResult(next)
      setError(null)
      setReceivedAt(at)
      setNow(at)
      return true
    }).catch((e: unknown) => {
      if (mine !== generation.current || (e instanceof DOMException && e.name === 'AbortError')) return false
      setError(e instanceof Error ? e.message : String(e))
      return false
    })
  }, [deviceID])

  useEffect(() => {
    const controller = new AbortController()
    setResult(null)
    setError(null)
    setSelected(null)
    setFilter(null)
    setEditing(false)
    load(controller.signal)
    const timer = window.setInterval(() => { if (!document.hidden) load() }, REFRESH_MS)
    // Every 5 s, so a port turns unknown at most 5 s after its reading runs out.
    const clock = window.setInterval(() => setNow(monotonic()), 5_000)
    return () => { controller.abort(); window.clearInterval(timer); window.clearInterval(clock); generation.current++ }
  }, [load])

  if (error && !result) {
    return (
      <div role="alert" className="ports-load-error">
        <Banner tone="critical">The ports could not be loaded: {error}</Banner>
        <Button onClick={() => load()}>Retry</Button>
      </div>
    )
  }
  if (!result) return <div role="status" className="panel-vitals-note">Loading ports…</div>

  const shownResult = expireRetained(result, receivedAt, now)
  const expired = shownResult !== result
  const ports = shownResult.ports
  const highlighted = hovered ?? active
  const selectedPort = ports.find((p) => p.key === selected)
  const closeEditor = (saved: boolean) => {
    setEditing(false)
    if (saved) load()
    requestAnimationFrame(() => editButton.current?.focus())
  }
  // A port picked on the drawing that the table's filter hides: show every row rather than hide the selection.
  const selectFromPanel = (key: string | null) => {
    setSelected(key)
    const port = ports.find((p) => p.key === key)
    if (port && filter && port.link !== filter) {
      setFilter(null)
      setAnnounce(`Showing all ports, so ${port.name} is in the table.`)
    }
  }
  return (
    <div className="ports" data-full={full || undefined}>
      {(error || expired) && (
        <div className="ports-load-error">
          <Banner tone="warning">
            {error ? `The last refresh failed (${error}). ` : ''}
            {expired ? 'No newer reading has arrived, and ports whose last reading is too old now show as unknown.' : 'What follows is the last reading the controller gave.'}
          </Banner>
          <Button onClick={() => load()}>Retry</Button>
        </div>
      )}
      <p className="ports-visually-hidden" aria-live="polite">{announce}</p>
      <PortsHeader result={shownResult} onOpenFull={onOpenFull} />
      {ports.length > 0 && (
        <>
          <FrontPanel
            ports={ports}
            selected={selected}
            highlighted={highlighted}
            onSelect={selectFromPanel}
            onHover={setHovered}
            onActive={setActive}
            custom={shownResult.order.custom}
          />
          <Legend ports={ports} />
          {selectedPort && selectedPort.link === 'unknown' && (
            <p className="ports-note" aria-live="polite">{selectedPort.name}: unknown. {selectedPort.link_reason}</p>
          )}
          <OrderNote result={shownResult} canOrder={canOrder} editing={editing} onEdit={() => setEditing(true)} editButton={editButton} />
          {editing && (
            <OrderEditor
              deviceID={deviceID}
              result={shownResult}
              onDone={closeEditor}
              onConflict={() => load()}
            />
          )}
          <PortTable
            ports={ports}
            swconfig={shownResult.kind === 'swconfig'}
            filter={filter}
            onFilter={setFilter}
            selected={selected}
            highlighted={highlighted}
            onSelect={setSelected}
            onHover={setHovered}
            onViewTraffic={() => {
              chart.current?.scrollIntoView?.({ block: 'start' })
              chart.current?.focus()
            }}
          />
          {selectedPort && <PortChart deviceID={deviceID} port={selectedPort} result={shownResult} canSetAlerts={canSetAlerts}
            onSettingSaved={() => load()} ref={chart} />}
        </>
      )}
    </div>
  )
}

/** The read's state in words: when it was read, and anything that keeps a port's state from being known. */
function PortsHeader({ result, onOpenFull }: { result: SwitchPortsResult; onOpenFull?: () => void }) {
  const source = result.kind === 'dsa' ? 'DSA switch ports' : result.kind === 'swconfig' ? 'swconfig switch' : null
  const minutes = Math.round(result.interval_seconds / 60)
  const tone = result.state === 'access_needed' || result.state === 'unreadable' ? 'critical'
    : result.state === 'stale' || result.state === 'partial' || result.state === 'unknown' ? 'warning' : null
  return (
    <div className="ports-head">
      <div className="ports-head-line">
        <span>
          {source && <>{source} · </>}
          {result.read_at
            ? <Age seconds={result.read_at} prefix="Read " />
            : result.state === 'waiting' || result.state === 'paused' ? 'Not read yet'
              : result.state === 'access_needed' || result.state === 'unreadable' ? 'Port status is unknown' : 'Port status hasn\u2019t been read yet'}
          {minutes > 0 && <> · read every {minutes} min</>}
        </span>
        {onOpenFull && result.ports.length > 0 && (
          <a className="ports-full-link" href={`/devices/${result.device_id}/ports`}
            onClick={(event) => {
              if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
              event.preventDefault()
              onOpenFull()
            }}>Open ports page</a>
        )}
      </div>
      {tone
        ? <Banner tone={tone}>{result.reason}</Banner>
        : (result.state !== 'ok' || result.ports.length === 0 || result.paused) && <p className="ports-note">{result.reason}</p>}
    </div>
  )
}

function FrontPanel({ ports, selected, highlighted, onSelect, onHover, onActive, custom }: {
  ports: SwitchPort[]
  selected: string | null
  highlighted: string | null
  onSelect: (key: string | null) => void
  onHover: (key: string | null) => void
  onActive: (key: string | null) => void
  custom: boolean
}) {
  const base = useId()
  const [cursor, setCursor] = useState(0)
  const [focused, setFocused] = useState(false)
  const at = Math.min(cursor, ports.length - 1)
  const idOf = (index: number) => `${base}-port-${index}`
  const move = (index: number) => {
    setCursor(index)
    onActive(ports[index].key)
    document.getElementById(idOf(index))?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
  }
  const onKeyDown = (event: ReactKeyboardEvent) => {
    const last = ports.length - 1
    switch (event.key) {
      case 'ArrowRight': case 'ArrowDown': move(Math.min(last, at + 1)); break
      case 'ArrowLeft': case 'ArrowUp': move(Math.max(0, at - 1)); break
      case 'Home': move(0); break
      case 'End': move(last); break
      case 'Enter': case ' ': {
        const key = ports[at].key
        onSelect(selected === key ? null : key)
        break
      }
      default: return
    }
    event.preventDefault()
  }
  return (
    <figure className="ports-figure">
      <div
        className="ports-panel"
        role="listbox"
        aria-label="Ports"
        aria-describedby={`${base}-caption`}
        tabIndex={0}
        aria-activedescendant={focused ? idOf(at) : undefined}
        onKeyDown={onKeyDown}
        onFocus={() => { setFocused(true); onActive(ports[at].key) }}
        onBlur={() => { setFocused(false); onActive(null) }}
      >
        {ports.map((port, index) => (
          <div
            key={port.key}
            id={idOf(index)}
            role="option"
            aria-selected={selected === port.key}
            aria-label={portLabel(port)}
            className="ports-port"
            data-link={port.link}
            data-selected={selected === port.key || undefined}
            data-highlight={highlighted === port.key || undefined}
            data-cursor={(focused && index === at) || undefined}
            data-fault={port.faults.length > 0 || undefined}
            onMouseEnter={() => onHover(port.key)}
            onMouseLeave={() => onHover(null)}
            onClick={() => { setCursor(index); onSelect(selected === port.key ? null : port.key) }}
          >
            <span className="ports-port-wan" aria-hidden>
              {port.wan ? 'WAN' : ''}{port.upstream && <span className="ports-port-up" title="Towards the internet">{'\u2191'}</span>}
            </span>
            <span className="ports-port-box" aria-hidden />
            <span className="ports-port-name" aria-hidden>{port.name}</span>
            {/* Printed, never painted: colour on the panel still means only that something is not fine. */}
            <span className="ports-port-speed" aria-hidden>{panelSpeed(port)}</span>
            {port.link === 'up' && port.duplex === 'half' && <span className="ports-port-speed" aria-hidden>half</span>}
          </div>
        ))}
      </div>
      <figcaption id={`${base}-caption`} className="ports-caption">
        {custom ? 'Schematic: order set on this controller, not physical position' : 'Schematic: order by name, not physical position'}
      </figcaption>
    </figure>
  )
}

/** What the panel prints under a port: its speed beside a link, "unknown" when that or the link is not known, and
 *  nothing for a port with no link, which has no speed to print. */
function panelSpeed(port: SwitchPort) {
  if (port.link === 'up') return port.speed_mbps != null ? linkSpeedShort(port.speed_mbps) : 'unknown'
  return port.link === 'unknown' ? 'unknown' : ''
}

/** One line listing only the states present. */
function Legend({ ports }: { ports: SwitchPort[] }) {
  const present = LINK_ORDER.filter((link) => ports.some((p) => p.link === link))
  return (
    <ul className="ports-legend" aria-label="Legend">
      {present.map((link) => (
        <li key={link}><span className="ports-legend-mark" data-link={link} aria-hidden />{LINK_WORD[link]}</li>
      ))}
      {ports.some((p) => p.faults.length > 0) && (
        <li><span className="ports-legend-bar" aria-hidden />Port alert condition met</li>
      )}
    </ul>
  )
}

function OrderNote({ result, canOrder, editing, onEdit, editButton }: {
  result: SwitchPortsResult; canOrder: boolean; editing: boolean; onEdit: () => void
  editButton: Ref<HTMLButtonElement>
}) {
  const { order } = result
  return (
    <div className="ports-order-note">
      {order.error && <Banner tone="warning">The saved port order cannot be read ({order.error}); ports are shown in name order. Saving an order replaces it.</Banner>}
      {order.custom && (
        <p className="ports-note">
          Order set by {order.changed_by || 'an account'}
          {order.changed_at ? <>, <Age seconds={order.changed_at} /></> : null}. Saved on this controller only; the router is not changed.
          {order.missing.length > 0 && <> The saved order names {order.missing.join(', ')}, which this switch no longer has; new ports follow the ordered ones.</>}
        </p>
      )}
      {canOrder && !editing && result.ports.length > 1 && (
        <Button ref={editButton} onClick={onEdit}>Change port order</Button>
      )}
    </div>
  )
}

/** The owner's correction of the drawing's order. Saved on the controller and audited; never sent to a router. */
function OrderEditor({ deviceID, result, onDone, onConflict }: {
  deviceID: number; result: SwitchPortsResult; onDone: (saved: boolean) => void
  /** Another save got there first: the parent reloads, resolving true once the current order is shown. */
  onConflict: () => Promise<boolean>
}) {
  const [keys, setKeys] = useState(() => result.ports.map((p) => p.key))
  // The revision the draft was made against. A background refresh must not move it, or a save would silently
  // replace an order someone else saved meanwhile.
  const [revision] = useState(result.order.revision)
  // The device the draft was made for: an ID since given to another device must not receive it.
  const [device] = useState(result.device_mac)
  const replaced = result.device_mac !== device
  // A refused save or reset: what the owner asked for, and whether the order now saved has been loaded to show.
  const [conflict, setConflict] = useState<{ op: 'save' | 'reset'; state: 'loading' | 'shown' | 'failed' } | null>(null)
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState<string | null>(null)
  const list = useRef<HTMLOListElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const byKey = useMemo(() => new Map(result.ports.map((p) => [p.key, p])), [result.ports])
  const headingID = useId()
  useEffect(() => { heading.current?.focus() }, [])
  const reload = (op: 'save' | 'reset') => {
    setConflict({ op, state: 'loading' })
    onConflict().then((ok) => setConflict((c) => c && { ...c, state: ok ? 'shown' : 'failed' }))
  }
  const onKeyDown = (e: ReactKeyboardEvent<HTMLElement>) => {
    // Escape closes the editor first, not the panel it is in.
    if (e.key !== 'Escape' || saving) return
    e.preventDefault()
    e.stopPropagation()
    onDone(false)
  }
  const shift = (index: number, by: -1 | 1) => {
    const next = keys.slice()
    const [moved] = next.splice(index, 1)
    next.splice(index + by, 0, moved)
    setKeys(next)
    // Focus follows the moved port, so repeated presses keep moving it.
    requestAnimationFrame(() => {
      const own = (dir: string) => list.current?.querySelector<HTMLButtonElement>(`[data-focus="${CSS.escape(`${dir}:${moved}`)}"]`)
      const target = own(by < 0 ? 'up' : 'down')
      ;(target && !target.disabled ? target : own(by < 0 ? 'down' : 'up'))?.focus()
    })
  }
  const save = (order: string[], against = revision) => {
    setSaving(true)
    setMessage(null)
    api.setPortOrder(deviceID, order, against, device).then(() => onDone(true)).catch((e: unknown) => {
      setSaving(false)
      if (e instanceof ApiError && e.status === 409) {
        reload(order.length === 0 ? 'reset' : 'save')
        return
      }
      setMessage(e instanceof ApiError || e instanceof Error ? e.message : String(e))
    })
  }
  return (
    <section className="ports-editor" aria-labelledby={headingID} onKeyDown={onKeyDown}>
      <h3 id={headingID} ref={heading} tabIndex={-1} className="panel-section-title">Port order</h3>
      <p className="ports-note">
        Put the ports in the order they are on the case. This is saved on this controller and recorded in the audit log;
        nothing is sent to the router.
      </p>
      <ol ref={list} className="ports-editor-list">
        {keys.map((key, index) => (
          <li key={key}>
            <span className="ports-editor-name">{byKey.get(key)?.name ?? key}{byKey.get(key)?.wan ? ' (WAN)' : ''}</span>
            <Button aria-label={`Move ${byKey.get(key)?.name ?? key} earlier`} data-focus={`up:${key}`}
              disabled={saving || index === 0} onClick={() => shift(index, -1)}>Earlier</Button>
            <Button aria-label={`Move ${byKey.get(key)?.name ?? key} later`} data-focus={`down:${key}`}
              disabled={saving || index === keys.length - 1} onClick={() => shift(index, 1)}>Later</Button>
          </li>
        ))}
      </ol>
      {message && <div role="alert"><Banner tone="critical">{message}</Banner></div>}
      {replaced ? (
        <div className="ports-editor-conflict" role="status">
          <p className="ports-note">
            This device was removed and another took its place since the editor was opened. Nothing was saved; cancel
            and review the new device's ports.
          </p>
        </div>
      ) : conflict && (
        <div className="ports-editor-conflict" role="status">
          {conflict.state === 'loading' && (
            <p className="ports-note">Someone else changed the port order meanwhile; nothing was saved. Loading the order now saved…</p>
          )}
          {conflict.state === 'failed' && (
            <>
              <p className="ports-note">Someone else changed the port order meanwhile; nothing was saved. The order now saved could not be loaded.</p>
              <Button onClick={() => reload(conflict.op)}>Load it again</Button>
            </>
          )}
          {conflict.state === 'shown' && (
            <>
              <p className="ports-note">
                Someone else changed the port order meanwhile; nothing was saved. The order now saved is{' '}
                {result.ports.map((p) => p.name).join(', ')}{result.order.custom ? '' : ' (name order)'}.{' '}
                {conflict.op === 'save'
                  ? 'Replace it with yours, or cancel to keep it.'
                  : result.order.custom ? 'Reset it to name order anyway, or cancel to keep it.' : 'It is already in name order.'}
              </p>
              {(conflict.op === 'save' || result.order.custom) && (
                <Button disabled={saving} onClick={() => {
                  const op = conflict.op
                  setConflict(null)
                  save(op === 'reset' ? [] : keys, result.order.revision)
                }}>
                  {conflict.op === 'reset' ? 'Reset to name order anyway' : 'Replace with my order'}
                </Button>
              )}
            </>
          )}
        </div>
      )}
      <div className="ports-editor-actions">
        <Button kind="primary" disabled={saving || conflict != null || replaced} onClick={() => save(keys)}>Save order</Button>
        <Button disabled={saving} onClick={() => onDone(false)}>Cancel</Button>
        {result.order.custom && <Button disabled={saving || conflict != null || replaced} onClick={() => save([])}>Reset to name order</Button>}
      </div>
    </section>
  )
}

function PortTable({ ports, swconfig, filter, onFilter, selected, highlighted, onSelect, onHover, onViewTraffic }: {
  ports: SwitchPort[]
  /** A swconfig switch: no port has an interface, traffic or neighbours of its own. */
  swconfig: boolean
  filter: Link | null
  onFilter: (link: Link | null) => void
  selected: string | null
  highlighted: string | null
  onSelect: (key: string | null) => void
  onHover: (key: string | null) => void
  /** Moves to the selected port's 24-hour chart below the table. */
  onViewTraffic: () => void
}) {
  // Link up and No link always; the other states only when a port has them, or while that filter is on (a refresh
  // can empty it, and the table must never stay filtered by a chip that is gone).
  const chips = LINK_ORDER.filter((link) => link === 'up' || link === 'down' || link === filter || ports.some((p) => p.link === link))
  const shown = filter ? ports.filter((p) => p.link === filter) : ports
  const chipGroup = useRef<HTMLDivElement>(null)
  const body = useRef<HTMLTableSectionElement>(null)
  // The table is one tab stop, as DataGrid's is: Up and Down move between rows, Left and Right reach a row's controls.
  const [cursor, setCursor] = useState(0)
  const at = Math.min(cursor, Math.max(0, shown.length - 1))
  const selectedIndex = shown.findIndex((p) => p.key === selected)
  useEffect(() => { if (selectedIndex >= 0) setCursor(selectedIndex) }, [selectedIndex])
  useLayoutEffect(() => {
    body.current?.querySelectorAll<HTMLElement>('button, a[href], [tabindex]:not(tr)').forEach((el) => {
      if (el.tabIndex !== -1) el.tabIndex = -1
    })
  })
  const focusRow = (index: number) => {
    const next = Math.max(0, Math.min(shown.length - 1, index))
    setCursor(next)
    body.current?.querySelector<HTMLElement>(`tr[data-index="${next}"]`)?.focus()
  }
  const onBodyKeyDown = (event: ReactKeyboardEvent<HTMLTableSectionElement>) => {
    const target = event.target as HTMLElement
    const row = target.closest<HTMLTableRowElement>('tr[data-index]')
    if (!row) return
    const index = Number(row.dataset.index)
    if (event.key === 'Escape' && target !== row) {
      event.preventDefault()
      event.stopPropagation()
      row.focus()
      return
    }
    const jump: Record<string, number> = { ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: shown.length - 1 }
    if (event.key in jump) {
      event.preventDefault()
      focusRow(jump[event.key])
      return
    }
    if (event.key === 'ArrowRight' || event.key === 'ArrowLeft') {
      const controls = Array.from(row.querySelectorAll<HTMLElement>('button, a[href]')).filter((el) => !el.hasAttribute('disabled'))
      const next = controls.indexOf(target) + (event.key === 'ArrowRight' ? 1 : -1)
      event.preventDefault()
      if (next < 0) row.focus()
      else controls[next]?.focus()
      return
    }
    if (target === row && (event.key === 'Enter' || event.key === ' ')) {
      event.preventDefault()
      const key = shown[index].key
      onSelect(selected === key ? null : key)
    }
  }
  const showAll = () => {
    const was = filter
    onFilter(null)
    // The button removes itself: focus goes back to the chip that was on.
    requestAnimationFrame(() => chipGroup.current?.querySelector<HTMLButtonElement>(`[data-link="${was}"]`)?.focus())
  }
  // A column no port can fill for the same reason (a swconfig switch has no per-port interface, so no neighbours and
  // no rates) is said once above the table rather than as an Unknown in every row.
  const sameReason = (reasonOf: (p: SwitchPort) => string | undefined, known: (p: SwitchPort) => boolean) => {
    const first = reasonOf(ports[0])
    return first && ports.every((p) => !known(p) && reasonOf(p) === first) ? first : null
  }
  const noNeighbours = sameReason((p) => p.connected_reason, (p) => p.connected_to.length > 0)
  const noRates = sameReason((p) => p.rate_reason, (p) => p.rx_rate != null || p.tx_rate != null || p.trend.length > 0)
  const columns = 4 + (noNeighbours ? 0 : 1) + (noRates ? 0 : 3)
  return (
    <div className="ports-table-block">
      <div className="ports-chips-row">
        <div className="ports-chips" role="group" aria-label="Filter table" ref={chipGroup}>
          {chips.map((link) => {
            const count = ports.filter((p) => p.link === link).length
            return (
              <button key={link} type="button" className="ports-chip" aria-pressed={filter === link} data-link={link}
                onClick={() => onFilter(filter === link ? null : link)}>
                {LINK_WORD[link]} <span className="ports-chip-count">{count}</span>
              </button>
            )
          })}
        </div>
        {filter && <button type="button" className="ports-show-all" onClick={showAll}>Show all ports</button>}
      </div>
      {swconfig && noNeighbours && noRates
        ? <p className="ports-note">This switch reports link state, and may report speed and duplex. Per-port traffic, errors and connected devices are unavailable.</p>
        : (noNeighbours || noRates) && (
          <ul className="ports-table-notes">
            {noNeighbours && <li>{noNeighbours}</li>}
            {noRates && <li>Receive and transmit are unknown. {noRates}</li>}
          </ul>
        )}
      <div className="ports-table-scroll">
        <table className="ports-table">
          <thead>
            <tr>
              <th scope="col">Port</th>
              <th scope="col">State</th>
              <th scope="col">Speed</th>
              <th scope="col">Duplex</th>
              {!noNeighbours && <th scope="col">Connected to</th>}
              {!noRates && <>
                <th scope="col" className="num">Receive</th>
                <th scope="col" className="num">Transmit</th>
                <th scope="col">24 h</th>
              </>}
            </tr>
          </thead>
          <tbody ref={body} onKeyDown={onBodyKeyDown}>
            {shown.length === 0 && (
              <tr><td colSpan={columns} className="ports-note">No port is in this state.</td></tr>
            )}
            {shown.map((port, index) => (
              <tr
                key={port.key}
                data-index={index}
                tabIndex={index === at ? 0 : -1}
                aria-label={portLabel(port)}
                data-selected={selected === port.key || undefined}
                data-highlight={highlighted === port.key || undefined}
                onMouseEnter={() => onHover(port.key)}
                onMouseLeave={() => onHover(null)}
                onFocus={() => { setCursor(index); onHover(port.key) }}
                onBlur={() => onHover(null)}
              >
                <th scope="row" data-label="Port">
                  <button type="button" className="ports-row-button" aria-pressed={selected === port.key}
                    onClick={() => onSelect(selected === port.key ? null : port.key)}>
                    {port.name}
                  </button>
                  {port.wan && <small>WAN</small>}
                  {port.upstream && <small>Towards the internet</small>}
                  {port.bridge && <small>{port.bridge}</small>}
                  {selected === port.key && (
                    <button type="button" className="ports-view-traffic" onClick={onViewTraffic}>View history</button>
                  )}
                </th>
                <td data-label="State">
                  {port.link === 'unknown'
                    ? <Unknown label="Unknown" why={port.link_reason || 'The router did not report this port\u2019s link state.'} />
                    : LINK_WORD[port.link]}
                  {port.link !== 'unknown' && port.link_reason && <small>{port.link_reason}</small>}
                  {port.stp_state && <small>Spanning tree: {port.stp_state}</small>}
                  {port.faults.map((fault) => (
                    <small key={fault.rule_id} className="ports-fault">{faultWords(fault)}</small>
                  ))}
                  {/* Opting out wins: an expect-empty setting on an opted-out port decides nothing, so it is not shown. */}
                  {port.alert_setting.expect_empty && !port.alert_setting.ghost_opt_out && <small>Nothing should be connected here</small>}
                  {port.alert_setting.ghost_opt_out && <small>Left out of ghost rules</small>}
                </td>
                {/* A port with no link has no speed or duplex: the desktop cells stay blank, and a card leaves the lines out. */}
                <td data-label="Speed" className="ports-speed" data-empty={!speedApplies(port) || undefined}>
                  {speedCell(port, 'speed')}
                  {port.link === 'up' && expectedNote(port)}
                </td>
                <td data-label="Duplex" data-empty={!speedApplies(port) || undefined}>{speedCell(port, 'duplex')}</td>
                {!noNeighbours && <td data-label="Connected to"><ConnectedTo port={port} /></td>}
                {!noRates && <>
                  <td data-label="Receive" data-rate className="num">{portRate(port.rx_rate, port)}</td>
                  <td data-label="Transmit" data-rate className="num">{portRate(port.tx_rate, port)}</td>
                  <td data-label="24 h" data-rate><PortTrend port={port} /></td>
                </>}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

/** Speed and duplex belong to a link that is up or whose state is not known; a port with no link has neither. */
function speedApplies(port: SwitchPort) {
  return port.link === 'up' || port.link === 'unknown'
}

/** A table cell for a port's speed or duplex: the reading, or "Unknown" with that field's own reason when the reading
 *  lacked it or the link itself is not known; nothing for a port with no link. */
function speedCell(port: SwitchPort, which: 'speed' | 'duplex') {
  if (port.link === 'unknown') {
    return <Unknown label="Unknown" why={`The link state is unknown, so its ${which} is too. ${port.link_reason ?? ''}`.trim()} />
  }
  if (port.link !== 'up') return null
  if (which === 'speed') {
    return port.speed_mbps != null ? linkSpeed(port.speed_mbps)
      : <Unknown label="Unknown" why={port.speed_reason || 'The router reported a link but not its speed.'} />
  }
  if (port.duplex) return port.duplex === 'half' ? 'Half' : 'Full'
  // speed_reason speaks of the duplex only when the speed was given; otherwise it is the speed's reason.
  const why = port.speed_mbps != null && port.speed_reason ? port.speed_reason : 'The router reported a link but not its duplex.'
  return <Unknown label="Unknown" why={why} />
}

/** Beside an up port's speed: what a degraded-link rule expects of it, when that is not simply the speed it has now, or
 *  when the owner set it. */
function expectedNote(port: SwitchPort) {
  if (port.expected_speed_mbps == null) return null
  const owner = port.expected_speed_source === 'owner'
  if (!owner && port.speed_mbps === port.expected_speed_mbps) return null
  return <small>Expected <span className="ports-speed-value">{linkSpeed(port.expected_speed_mbps)}</span>{owner ? ', set by the owner' : ', the highest in 7 days'}</small>
}

function portRate(value: number | null, port: SwitchPort) {
  if (value != null) return rate(value, 'B/s')
  return <Unknown why={port.rate_reason || 'No rate is recorded for this port.'} />
}

function ConnectedTo({ port }: { port: SwitchPort }) {
  if (port.connected_to.length === 0) {
    if (port.connected_reason) return <Unknown why={port.connected_reason} />
    return <span className="ports-muted">Nothing seen</span>
  }
  return (
    <>
      <ul className="ports-connected">
        {port.connected_to.map((n) => (
          <li key={n.node}>
            {n.label}
            {n.kind === 'client' && n.mac && n.label !== n.mac && <small>{n.mac}</small>}
          </li>
        ))}
      </ul>
      {/* Retained from an earlier read: said beside the names, so they do not read as current. */}
      {port.connected_reason && <small>{port.connected_reason}</small>}
    </>
  )
}

const TREND_STEP = 300

/**
 * Receive plus transmit over the same 24 hours and 5-minute grid as the detail chart, so one line says how busy the
 * port was and when; a bucket with no reading, or missing either direction, is left empty rather than bridged,
 * including at either end, so a short run of readings does not stretch across the whole row.
 */
function PortTrend({ port }: { port: SwitchPort }) {
  const values = useMemo(() => {
    if (port.trend.length === 0) return []
    const byBucket = new Map(port.trend.map((pt) => [Math.floor(pt.ts / TREND_STEP), pt]))
    const last = Math.floor(Date.now() / 1000 / TREND_STEP)
    const first = last - 86_400 / TREND_STEP + 1
    const out: Array<number | null> = []
    for (let b = first; b <= last; b++) {
      const pt = byBucket.get(b)
      out.push(pt && pt.rx != null && pt.tx != null ? pt.rx + pt.tx : null)
    }
    return out.some((v) => v != null) ? out : []
  }, [port.trend])
  return (
    <Trend
      values={values}
      label={({ min, max }) => `${port.name} traffic over 24 hours, receive plus transmit, from ${rate(min, 'B/s')} to ${rate(max, 'B/s')}`}
      empty={<Unknown why={port.rate_reason || 'No rate is recorded for this port.'} />}
    />
  )
}

type PortRangeID = '6h' | '24h' | '7d' | '30d'
/** The Insights ranges (Statistics), so a port's history reads over the same spans as everything else's. */
const PORT_RANGES = [
  { id: '6h', short: '6 h', label: '6 hours', seconds: 6 * 60 * 60 },
  { id: '24h', short: '24 h', label: '24 hours', seconds: 24 * 60 * 60 },
  { id: '7d', short: '7 d', label: '7 days', seconds: 7 * 24 * 60 * 60 },
  { id: '30d', short: '30 d', label: '30 days', seconds: 30 * 24 * 60 * 60 },
] as const satisfies readonly (RangeOption<PortRangeID> & { seconds: number })[]

/** The stored history is reread this often while the chart is open. */
const HISTORY_REFRESH_MS = 5 * 60_000

type HistoryID = 'carrier' | 'speed' | 'rx_errors' | 'tx_errors' | 'rx' | 'tx'
/** Each chart's name in the history section's one spoken status. */
const HISTORY_TITLES: Record<HistoryID, string> = {
  carrier: 'link', speed: 'speed', rx_errors: 'receive errors', tx_errors: 'transmit errors', rx: 'receive rate', tx: 'transmit rate',
}
interface HistoryQuery { id: HistoryID; kind: string; key: string }
/** One answer for a port and range. `retained` are the series whose latest read failed and whose earlier answer for
 *  the same port and range is still shown; `failed` are those with nothing to show. */
interface HistoryLoad {
  source: string; series: Partial<Record<HistoryID, { series: Series; window: [number, number] }>>; failed: HistoryID[]; retained: HistoryID[]
}

/**
 * The selected port's stored history under the table, over an Insights range: whether it had link, its speed, its
 * receive and transmit errors and (DSA) its traffic. swconfig gives no counters, so a swconfig port has the first two.
 * 7 and 30 days read hourly points, which a chart this narrow can draw.
 */
function PortChart({ deviceID, port, result, canSetAlerts, onSettingSaved, ref }: {
  deviceID: number; port: SwitchPort; result: SwitchPortsResult; canSetAlerts: boolean; onSettingSaved: () => void; ref?: Ref<HTMLElement>
}) {
  const swconfig = result.kind === 'swconfig'
  const [range, setRange] = useState<PortRangeID>('24h')
  const [revision, setRevision] = useState(0)
  const [loaded, setLoaded] = useState<HistoryLoad | null>(null)
  const queries = useMemo<HistoryQuery[]>(() => {
    const out: HistoryQuery[] = [
      { id: 'carrier', kind: 'port_carrier', key: port.key },
      { id: 'speed', kind: 'port_speed_mbps', key: port.key },
    ]
    if (!swconfig) {
      out.push({ id: 'rx_errors', kind: 'port_rx_errors', key: port.key }, { id: 'tx_errors', kind: 'port_tx_errors', key: port.key })
      if (port.interface) {
        out.push({ id: 'rx', kind: 'iface_rx_bps', key: port.interface }, { id: 'tx', kind: 'iface_tx_bps', key: port.interface })
      }
    }
    return out
  }, [port.key, port.interface, swconfig])
  const source = JSON.stringify([deviceID, range, queries])

  useEffect(() => {
    const timer = window.setInterval(() => { if (!document.hidden) setRevision((v) => v + 1) }, HISTORY_REFRESH_MS)
    return () => window.clearInterval(timer)
  }, [])
  useEffect(() => {
    // A newer range, port or refresh owns the answer: an older request still in flight is dropped.
    let active = true
    const to = Math.floor(Date.now() / 1000)
    const from = to - PORT_RANGES.find((r) => r.id === range)!.seconds
    const hourly = range === '7d' || range === '30d'
    Promise.allSettled(queries.map((q) => api.stats(q.kind, deviceID, q.key, from, to, hourly))).then((settled) => {
      if (!active) return
      setLoaded((previous) => {
        const earlier = previous?.source === source ? previous : null
        const next: HistoryLoad = { source, series: {}, failed: [], retained: [] }
        settled.forEach((result, i) => {
          const id = queries[i].id
          if (result.status === 'fulfilled') {
            next.series[id] = { series: result.value, window: [from, to] }
          } else if (earlier?.series[id]) {
            // The earlier answer for this port and range stays, with its own window, said to be the earlier one,
            // rather than a blank; the other charts keep their new window.
            next.series[id] = earlier.series[id]
            next.retained.push(id)
          } else {
            next.failed.push(id)
          }
        })
        return next
      })
    })
    return () => { active = false }
  }, [source, queries, deviceID, range, revision])

  const current = loaded?.source === source ? loaded : null
  const option = PORT_RANGES.find((r) => r.id === range)!
  const retry = <Button onClick={() => setRevision((v) => v + 1)}>Retry</Button>
  // One sentence for the whole port only when every read answered: a refresh that failed, even over an earlier empty
  // answer, keeps its own chart's failure note and Retry.
  const nothingStored = current != null && current.failed.length === 0 && current.retained.length === 0 &&
    queries.every((q) => (current.series[q.id]?.series.points.length ?? 0) === 0)
  const chart = (id: HistoryID, title: string, opts: {
    format: (v: number, step?: number) => string
    value?: (p: Point) => number
    ceiling?: number
    /** The least span the axis shows from zero: 100 keeps a percentage axis at 0–100% whatever the readings. */
    minSpan?: number
    band?: string
    empty: string
    /** Moments to mark on the chart, from the stored points as read, and what the marks mean. */
    marks?: { at: (points: Point[], resolution: string) => number[]; meaning: (n: number, resolution: string) => string }
  }) => {
    if (!queries.some((q) => q.id === id)) return null
    let body
    if (!current) {
      body = <p className="ports-note" role="status">Loading…</p>
    } else if (current.failed.includes(id)) {
      body = <p className="ports-note">This chart could not be read from the controller. {retry}</p>
    } else {
      const { series, window: win } = current.series[id] ?? { series: undefined, window: undefined }
      const resolution = series?.resolution ?? '5m'
      const step = resolution === '1h' ? 'hourly' : '5-minute'
      const raw = series?.points ?? []
      const mapped = opts.value
        ? raw.map((p) => { const v = opts.value!(p); return { ...p, avg: v, min: v, max: v } })
        : raw
      const plotted = win ? alignChartPoints(mapped, win, resolution) : []
      const marks = opts.marks && win ? opts.marks.at(raw, resolution).filter((t) => t >= win[0] && t <= win[1]) : undefined
      const marksNote = marks && opts.marks ? opts.marks.meaning(marks.length, resolution) : ''
      // The summary says what the chart draws, so a reading outside the drawn window is in neither.
      const drawn = plotted.filter((p): p is TimeChartPoint & { avg: number; min: number; max: number } =>
        p.avg != null && p.min != null && p.max != null)
      const last = drawn.at(-1)
      const what = `${port.name} ${title.toLowerCase()}`
      body = (
        <>
          {current.retained.includes(id) && win && (
            <p className="ports-note">
              The latest read of this chart failed; this is the one read at {dateTime(win[1])}. {retry}
            </p>
          )}
          {drawn.length === 0 ? <p className="ports-note">{opts.empty}</p> : (
            <TimeChart points={plotted} label={what} marks={marks}
              format={opts.format} height={120} floor="zero" ceiling={opts.ceiling} minSpan={opts.minSpan} window={win}
              note={[`${step} points`, opts.band, marksNote].filter(Boolean).join(' · ')} emptyNote={opts.empty}
              // A point is a bucket, not one reading: the summary names the bucket it stands for.
              summary={last && `${what} over the last ${option.label}, ${step} points: latest ${opts.format(last.avg)} in ` +
                `the ${resolution === '1h' ? 'hour' : '5 minutes'} from ${dateTime(last.ts)}; lowest ` +
                `${opts.format(Math.min(...drawn.map((p) => p.min)))}, highest ${opts.format(Math.max(...drawn.map((p) => p.max)))}.` +
                (marksNote ? ` ${marksNote}.` : '')} />
          )}
        </>
      )
    }
    return (
      <div className="ports-history-cell" key={id}>
        <h4 className="ports-chart-title">{title}</h4>
        {body}
      </div>
    )
  }
  const historyStatus = !current ? '' : (() => {
    const titles = (ids: HistoryID[]) => ids.map((id) => HISTORY_TITLES[id]).join(', ')
    const parts = []
    if (current.failed.length) parts.push(`Could not be read: ${titles(current.failed)}.`)
    if (current.retained.length) parts.push(`Latest read failed, earlier one shown: ${titles(current.retained)}.`)
    return parts.join(' ')
  })()
  // avg times cnt gives back the bucket's whole count, less floating-point noise ((29 / 7) * 7 is 29.000000000000004).
  const errorsPerBucket = (p: Point) => Math.round(p.avg * p.cnt)
  // Error counts are whole numbers: an axis tick between two of them is left unlabelled.
  const wholeErrors = (v: number) => Number.isInteger(v) ? decimal(v) : ''
  const errorsEmpty = 'No error count was recorded in this range. A count is the increase since the port\u2019s ' +
    'previous reading, so a first reading, one after a counter reset or a restart, or one more than ten minutes ' +
    'after the last gives none.'
  // A count lands in the bucket where it was read and covers the time since the reading before (at most ten minutes).
  const errorsTitle = (dir: string) => `${dir} errors read per ${range === '7d' || range === '30d' ? 'hour' : '5 minutes'}`
  const errorsBand = 'each point totals the increases read in it; one increase can cover up to 10 minutes'
  return (
    <section ref={ref} tabIndex={-1} className="ports-chart" aria-label={`${port.name} history`}>
      <div className="ports-chart-head">
        <h3 className="panel-section-title">{port.name}: last {option.label}</h3>
        <RangeControl label={`${port.name} history range`} options={PORT_RANGES} value={range} onChange={setRange} />
      </div>
      <p className="ports-note">
        {port.link === 'up' ? `Now: link up, ${speedWords(port)}.` : port.link === 'unknown' ? 'Now: unknown.' : `Now: ${LINK_WORD[port.link].toLowerCase()}.`}
        {!swconfig && <>
          {' '}Latest receive {port.rx_rate != null ? rate(port.rx_rate, 'B/s') : 'unknown'}, transmit{' '}
          {port.tx_rate != null ? rate(port.tx_rate, 'B/s') : 'unknown'}
          {port.rx_rate == null || port.tx_rate == null ? `. ${port.rate_reason || 'No rate is recorded for this port.'}` : '.'}
        </>}
      </p>
      {(port.rx_bytes != null || port.tx_bytes != null) && (
        <p className="ports-note">
          Counted since the router last reset its counters: received {port.rx_bytes != null ? volume(port.rx_bytes) : 'not known'},
          sent {port.tx_bytes != null ? volume(port.tx_bytes) : 'not known'}.
        </p>
      )}
      {swconfig && <p className="ports-note">A swconfig switch gives no error or traffic counters for a port, so only link and speed are recorded.</p>}
      <PortAlerts key={`${port.key}:${port.alert_setting.revision}:${result.device_mac}`} deviceID={deviceID} port={port} result={result}
        canSet={canSetAlerts} onSaved={onSettingSaved} />
      {/* One live region, always mounted, so a refresh that fails is announced; the details and Retry stay by each chart. */}
      <p className="ports-sr-only" role="status">{historyStatus}</p>
      {nothingStored ? (
        <p className="ports-note ports-history-empty">
          Nothing was recorded for {port.name} in the last {option.label}. A reading is stored each time the controller
          reads the switch&rsquo;s ports, about every five minutes.
        </p>
      ) : <>
        <p className="ports-note">A gap in a line is a time with no reading, not a zero.</p>
        <div className="ports-history">
          {chart('carrier', 'Readings with link up (%)', {
            format: (v) => percent(v), value: (p) => p.avg * 100, ceiling: 100, minSpan: 100,
            empty: 'No link reading was recorded in this range.',
            marks: {
              // The rule counts changes between five-minute reads; an hourly point cannot show them, so it marks none.
              at: (points, resolution) => resolution === '1h' ? [] : linkChanges(points, resolution),
              meaning: (n, resolution) => resolution === '1h' ? 'link changes are marked only on 5-minute points, in the 6-hour and 24-hour ranges'
                : n === 0 ? 'no link change seen between reads'
                : `\u25BC marks at least ${n === 1 ? '1 link change' : `${decimal(n)} link changes`} seen between reads, about 5 minutes apart; brief drops between two reads are missed, and close marks are drawn as one with a count and a line over the time they span`,
            },
          })}
          {chart('speed', 'Average reported speed', {
            // The axis's zero is no speed anyone negotiated; it reads in the chart's own unit rather than "0 bps".
            format: (v) => v === 0 ? '0 Mbps' : linkSpeed(v), band: 'band: lowest to highest',
            empty: 'No speed was recorded in this range. One is stored only beside a reading of link that carried a speed.',
          })}
          {chart('rx_errors', errorsTitle('Receive'), { format: wholeErrors, value: errorsPerBucket, band: errorsBand, empty: errorsEmpty })}
          {chart('tx_errors', errorsTitle('Transmit'), { format: wholeErrors, value: errorsPerBucket, band: errorsBand, empty: errorsEmpty })}
          {chart('rx', 'Average receive rate', { format: (v) => rate(v, 'B/s'), band: 'band: lowest to highest', empty: 'No receive rate was recorded in this range.' })}
          {chart('tx', 'Average transmit rate', { format: (v) => rate(v, 'B/s'), band: 'band: lowest to highest', empty: 'No transmit rate was recorded in this range.' })}
        </div>
      </>}
    </section>
  )
}

/**
 * The link changes stored link readings show, as the controller counts them for the flapping rule: a bucket that holds
 * both states has at least one (marked at its middle), and two buckets one read apart that each hold one state,
 * different, have one between them (marked where the later begins). A change across a gap is not marked, since when
 * and whether it happened is not known. Only changes seen between reads: a drop and return between two reads leaves
 * no trace.
 */
export function linkChanges(points: Point[], resolution: string): number[] {
  const step = resolution === '1h' ? 3600 : 300
  const out: number[] = []
  points.forEach((p, i) => {
    if (p.min !== p.max) out.push(p.ts + step / 2)
    const prev = points[i - 1]
    // Only between buckets exactly one apart: a change across a missing bucket is never marked, as the rule counts.
    if (prev && p.ts - prev.ts === step && prev.min === prev.max && p.min === p.max && prev.min !== p.min) out.push(p.ts)
  })
  return out.sort((a, b) => a - b)
}

/** The usual negotiated speeds offered as an expected speed, in Mb/s. */
const SPEEDS = [10, 100, 1000, 2500, 5000, 10000, 25000, 40000, 100000, 200000, 400000]

/**
 * What the port alert rules make of the selected port: the link changes seen in the last hour, the speed expected of
 * it, the owner's settings and the rules it is past now. The owner can change the settings here; they are saved on this
 * controller and audited, and nothing is sent to the router.
 */
function PortAlerts({ deviceID, port, result, canSet, onSaved }: {
  deviceID: number; port: SwitchPort; result: SwitchPortsResult; canSet: boolean; onSaved: () => void
}) {
  // The setting the draft is compared with: the PUT's answer once saved, so the form settles even if the refresh fails.
  const [setting, setSetting] = useState(port.alert_setting)
  const [draft, setDraft] = useState<PortSettingInput>({ speed_mbps: setting.speed_mbps, expect_empty: setting.expect_empty, ghost_opt_out: setting.ghost_opt_out })
  // The revision and device the draft was made against: a background refresh must not move them; a save does.
  const [revision, setRevision] = useState(setting.revision)
  const [device] = useState(result.device_mac)
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState<{ tone: 'critical' | 'warning'; text: string } | null>(null)
  const headingID = useId()
  const ghostNoteID = useId()
  // Only a DSA switch's forwarding table can place an address on a port, so only there do ghost settings mean anything.
  const ghostable = result.kind === 'dsa'
  const changed = draft.speed_mbps !== setting.speed_mbps || draft.expect_empty !== setting.expect_empty || draft.ghost_opt_out !== setting.ghost_opt_out
  const rules = result.port_alert_rules
  const enabled = rules.filter((rule) => rule.enabled)
  const history = port.expected_speed_source === 'history' ? port.expected_speed_mbps : null
  const save = () => {
    setSaving(true)
    setMessage(null)
    api.setPortSetting(deviceID, port.key, draft, revision, device).then((answer) => {
      setSetting(answer.setting)
      setRevision(answer.setting.revision)
      setSaving(false)
      onSaved()
    }).catch((e: unknown) => {
      setSaving(false)
      if (e instanceof ApiError && e.status === 409) {
        setMessage({ tone: 'warning', text: `${e.message} The current settings are being loaded.` })
        onSaved()
        return
      }
      setMessage({ tone: 'critical', text: e instanceof Error ? e.message : String(e) })
    })
  }
  return (
    <div className="ports-alerts" role="group" aria-labelledby={headingID}>
      <h4 id={headingID} className="ports-chart-title">Port alerts</h4>
      {result.alerts_reason && <p className="ports-note">No port can be judged now: {result.alerts_reason}.</p>}
      <ul className="ports-alerts-facts">
        {port.faults.map((fault) => <li key={fault.rule_id} className="ports-fault">{faultWords(fault)}</li>)}
        <li>
          Link changes seen between reads in the last hour:{' '}
          {port.transitions != null ? `at least ${decimal(port.transitions)}` : 'unknown, no current reading'}. Reads are about five minutes
          apart, so a brief drop and return between two reads is missed.
        </li>
        <li>
          Expected speed:{' '}
          {port.expected_speed_mbps == null ? 'none yet; no speed was stored for this port in the last 7 days'
            : `${linkSpeed(port.expected_speed_mbps)}, ${port.expected_speed_source === 'owner' ? 'set by the owner' : 'the highest it negotiated in the last 7 days'}`}.
        </li>
        {setting.ghost_opt_out
          ? <li>Left out of ghost rules{setting.expect_empty ? '; this wins over “nothing should be connected here”, so no address held here is a ghost' : ''}.</li>
          : setting.expect_empty && <li>Nothing should be connected here: a device address held on this port is a ghost.</li>}
        {result.ghost_reason && !setting.ghost_opt_out && <li>Ghosts cannot be decided on this switch: {result.ghost_reason}.</li>}
      </ul>
      <p className="ports-note">
        {rules.length === 0 ? 'No port alert rule is set for this switch, so nothing here alerts. Rules are created on Alerts.'
          : enabled.length === 0 ? `This switch has ${rules.length === 1 ? 'a port rule' : `${rules.length} port rules`}, none enabled, so nothing here alerts.`
          : `Enabled port rules on this switch: ${enabled.map((rule) => rule.name).join(', ')}.`}
      </p>
      {setting.revision > 0 && setting.changed_at != null && (
        <p className="ports-note">
          Settings changed{setting.changed_by ? ` by ${setting.changed_by}` : ''}, <Age seconds={setting.changed_at} />. Saved on this controller only; the router is not changed.
        </p>
      )}
      {canSet && (
        <form className="ports-alerts-form" onSubmit={(event) => { event.preventDefault(); save() }}>
          <fieldset disabled={saving} className="ports-alerts-fields">
            <legend className="ports-visually-hidden">{port.name} alert settings</legend>
            <label>
              Expected speed
              <select value={draft.speed_mbps ?? ''} onChange={(event) => setDraft({ ...draft, speed_mbps: event.target.value === '' ? null : Number(event.target.value) })}>
                <option value="">{history != null ? `Highest in the last 7 days (now ${linkSpeed(history)})` : 'Highest in the last 7 days'}</option>
                {[...new Set([...SPEEDS, ...(draft.speed_mbps != null ? [draft.speed_mbps] : [])])].sort((a, b) => a - b)
                  .map((mbps) => <option key={mbps} value={mbps}>{linkSpeed(mbps)}</option>)}
              </select>
            </label>
            {/* Only a DSA switch can place an address on a port; a setting already saved can still be cleared. */}
            <label className="ports-alerts-check">
              <input type="checkbox" checked={draft.expect_empty} disabled={!ghostable && !draft.expect_empty} aria-describedby={ghostable ? undefined : ghostNoteID}
                onChange={(event) => setDraft({ ...draft, expect_empty: event.target.checked })} />
              Nothing should be connected here
            </label>
            <label className="ports-alerts-check">
              <input type="checkbox" checked={draft.ghost_opt_out} disabled={!ghostable && !draft.ghost_opt_out} aria-describedby={ghostable ? undefined : ghostNoteID}
                onChange={(event) => setDraft({ ...draft, ghost_opt_out: event.target.checked })} />
              Leave this port out of ghost rules
            </label>
            {ghostable
              ? draft.expect_empty && draft.ghost_opt_out && <p className="ports-note">Leaving the port out wins: no address held here is counted as a ghost.</p>
              : <p className="ports-note" id={ghostNoteID}>Ghost settings need a DSA switch: a swconfig switch port has no interface of its own, so the forwarding table cannot place an address on it.</p>}
          </fieldset>
          <p className="ports-note">Saved on this controller and recorded in the audit log; nothing is sent to the router.</p>
          {message && <div role="alert"><Banner tone={message.tone}>{message.text}</Banner></div>}
          {result.device_mac !== device
            ? <p className="ports-note" role="status">This device was removed and another took its place; nothing can be saved here.</p>
            : <div className="ports-editor-actions">
              <Button kind="primary" type="submit" disabled={saving || !changed}>Save port settings</Button>
              {changed && <Button disabled={saving} onClick={() => setDraft({ speed_mbps: setting.speed_mbps, expect_empty: setting.expect_empty, ghost_opt_out: setting.ghost_opt_out })}>Undo changes</Button>}
            </div>}
        </form>
      )}
    </div>
  )
}
