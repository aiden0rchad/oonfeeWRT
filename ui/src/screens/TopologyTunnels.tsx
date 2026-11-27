import type { ReactNode } from 'react'
import type { TopologyEvidence, TopologyTunnel, TopologyWireGuardState } from '../lib/api'
import { PanelSection, PropertyPanel, PropList, PropRow } from '../components/PropertyPanel'
import { Age } from '../components/Quantity'
import { dateTimeMs, decimal } from '../lib/format'

/**
 * WireGuard tunnels on the topology (Phase 34). A tunnel is a WireGuard peer of one router: drawn to the far end
 * only when the controller named it by evidence (another adopted router whose endpoint, tunnel address, peer back
 * and fresh handshakes all agree, or a client the router's own neighbour table confirms at a LAN endpoint),
 * otherwise a leaf marked unresolved, with the reason. It is never part of the tree, never measured: a peer is
 * configuration and runtime state, and a handshake is not proof the tunnel carries traffic.
 */

/** The words for each kind of tunnel evidence, in the order the panel lists them. */
export const tunnelEvidenceWords: Record<string, string> = {
  wireguard_peer: 'WireGuard peer, read from the router',
  tunnel_endpoint_address: "Endpoint is the far router's address",
  tunnel_allowed_ip: "Allowed IP is the far router's tunnel address",
  tunnel_reverse_peer: 'The far router has a peer pointing back, both recently shook hands',
  tunnel_client_address: "Endpoint is a host this router's neighbour table confirms on its LAN",
}

const stateWords: Record<string, string> = {
  not_read: 'Not read yet',
  unavailable: 'WireGuard unavailable',
  absent: 'No WireGuard interfaces',
  no_peers: 'No peers configured',
  peers: 'Peers read',
}

/** The drawn sample of a tunnel line: dashed, in its own colour, for the legend, the list and the panel. */
export function TunnelSample({ resolved = true }: { resolved?: boolean }) {
  return (
    <svg className="topology-tunnel-sample" data-resolved={resolved} width="24" height="8" viewBox="0 0 24 8" aria-hidden="true" focusable="false">
      <line x1="1" y1="4" x2="23" y2="4" />
    </svg>
  )
}

function shortKey(key: unknown) {
  return typeof key === 'string' && key.length > 12 ? `${key.slice(0, 8)}\u2026` : String(key ?? '')
}

function peerOf(tunnel: TopologyTunnel) {
  return tunnel.evidence.find((evidence) => evidence.kind === 'wireguard_peer')?.detail ?? {}
}

/** A tunnel's name: its far end (or "Unresolved peer") and the router interface it is on. */
export function tunnelName(tunnel: TopologyTunnel, nameOf: (id: string) => string) {
  return `${tunnel.resolved ? tunnel.child_name : 'Unresolved peer'} via ${nameOf(tunnel.parent_id)} ${tunnel.parent_port}`
}

/** The tunnels and the routers whose tunnels cannot be drawn, below the map or the table. */
export function TunnelList({ tunnels, states, nameOf, deviceNode, openID, onOpen }: {
  tunnels: TopologyTunnel[]
  states: TopologyWireGuardState[]
  nameOf: (id: string) => string
  /** The map node of an adopted device, by device ID. */
  deviceNode: (deviceID: number) => string | undefined
  openID: string | null
  onOpen: (id: string) => void
}) {
  const byRouter = new Map<string, TopologyTunnel[]>()
  for (const tunnel of tunnels) byRouter.set(tunnel.parent_id, [...(byRouter.get(tunnel.parent_id) ?? []), tunnel])
  const blocked = states.filter((state) => state.state === 'unavailable' || state.routes_reason)
  const quiet = states.filter((state) => state.state === 'absent' || state.state === 'no_peers' || state.state === 'not_read')
  const unchecked = states.filter((state) => state.state === 'unavailable' || state.state === 'not_read' || state.routes_reason).length
  // Shown whenever some router's tunnels are missing, a read still pending included: the gap is said, never hidden.
  if (tunnels.length === 0 && unchecked === 0) return null
  const resolved = tunnels.filter((tunnel) => tunnel.resolved).length
  const missing = `tunnels could not be read on ${decimal(unchecked)} ${unchecked === 1 ? 'router' : 'routers'}, so their peers are missing`
  return (
    <section className="topology-tunnels" aria-labelledby="topology-tunnels-title">
      <div className="topology-tunnels-head">
        <h2 id="topology-tunnels-title">WireGuard tunnels</h2>
        <span className="topology-note">
          {tunnels.length === 0 && unchecked === states.length
            ? 'Tunnels could not be read on any router, so no tunnel can be shown.'
            : tunnels.length === 0
              ? `No peers found on the routers that could be read; ${missing}.`
              : <>
                {decimal(tunnels.length)} {tunnels.length === 1 ? 'peer' : 'peers'}, {decimal(resolved)} with a known far end
                {unchecked > 0 ? `; ${missing}` : ''}.
                Read from WireGuard state, not measured: a tunnel is drawn only where the evidence names its far end.
              </>}
        </span>
      </div>
      <ul className="topology-tunnel-routers">
        {[...byRouter.entries()].map(([router, list]) => (
          <li key={router}>
            <span className="topology-tunnel-router">{nameOf(router)}</span>
            <ul className="topology-tunnel-rows">
              {list.map((tunnel) => {
                const peer = peerOf(tunnel)
                return (
                  <li key={tunnel.id}>
                    <button type="button" className="topology-tunnel-row" data-resolved={tunnel.resolved} data-tunnel-row={tunnel.id}
                      data-selected={openID === tunnel.id || undefined} aria-current={openID === tunnel.id || undefined}
                      onClick={() => onOpen(tunnel.id)}>
                      <span className="topology-tunnel-port">{tunnel.parent_port}</span>
                      <TunnelSample resolved={tunnel.resolved} />
                      <span className="topology-tunnel-end" data-resolved={tunnel.resolved}>
                        {tunnel.resolved ? tunnel.child_name : 'Far end unresolved'}
                      </span>
                      <span className="topology-tunnel-meta">
                        {tunnel.resolved ? 'inferred' : `peer ${shortKey(peer.public_key)}`}
                      </span>
                    </button>
                  </li>
                )
              })}
            </ul>
          </li>
        ))}
        {blocked.map((state) => {
          const node = deviceNode(state.device_id)
          return (
            <li key={`state-${state.device_id}`}>
              <span className="topology-tunnel-router">{node ? nameOf(node) : `Device ${state.device_id}`}</span>
              <p className="topology-tunnel-blocked">
                <strong>{state.state === 'unavailable' ? stateWords.unavailable : 'Tunnels not drawn'}</strong>
                {' '}{state.state === 'unavailable' ? state.reason : state.routes_reason}
              </p>
            </li>
          )
        })}
      </ul>
      {quiet.length > 0 && (
        <p className="topology-note">
          {quiet.map((state) => {
            const node = deviceNode(state.device_id)
            return `${node ? nameOf(node) : `Device ${state.device_id}`}: ${(stateWords[state.state] ?? state.state).toLowerCase()}`
          }).join('; ')}.
        </p>
      )}
    </section>
  )
}

function evidenceLine(evidence: TopologyEvidence): ReactNode {
  const summary = typeof evidence.detail.summary === 'string' ? evidence.detail.summary : ''
  if (evidence.kind !== 'wireguard_peer') return summary
  const allowed = Array.isArray(evidence.detail.allowed_ips) ? (evidence.detail.allowed_ips as string[]) : []
  const endpoint = evidence.detail.endpoint
  return `Endpoint ${endpoint === 'unreadable' ? 'unreadable' : endpoint || '(none)'}; allowed IPs ${allowed.length ? allowed.join(', ') : '(none)'}.`
}

/** The property panel of one tunnel: its ends, what it is and is not, and every piece of evidence. */
export function TunnelPanel({ tunnel, nameOf, onShow, now, stepper, markPosition, mapNote, ...common }: {
  tunnel: TopologyTunnel
  nameOf: (id: string) => string
  /** Opens a node's own panel; undefined for a node not on the map, which is then plain text. */
  onShow?: (id: string) => (() => void) | undefined
  now: number
  stepper?: { noun: string; onPrevious?: () => void; onNext?: () => void }
  /** "1 of 2 peers on this mark", when opened from a map mark that stands for several peers. */
  markPosition?: string
  /** Why a resolved tunnel is not drawn on the map, and what would show it. */
  mapNote?: ReactNode
  onClose: () => void
  focusRow?: () => boolean
  focusRequest?: number
}) {
  const peer = peerOf(tunnel)
  const handshake = typeof peer.latest_handshake === 'number' ? peer.latest_handshake : 0
  const end = (id: string, label: string) => {
    const name = id.startsWith('tunnel:') ? 'Unresolved peer' : id === tunnel.child_id && tunnel.child_name ? tunnel.child_name : nameOf(id)
    const open = id.startsWith('tunnel:') ? undefined : onShow?.(id)
    return (
      <PropRow label={label}>
        {open
          ? <button type="button" className="topology-text-button" onClick={open}><span>{name}</span></button>
          : <span>{name}</span>}
      </PropRow>
    )
  }
  return (
    <PropertyPanel
      key="tunnel-panel"
      {...common}
      name={tunnelName(tunnel, nameOf)}
      glyph={<TunnelSample resolved={tunnel.resolved} />}
      meta={<span>{tunnel.resolved ? 'Inferred' : 'Unresolved'} · WireGuard tunnel</span>}
      stepper={stepper}
    >
      <PanelSection title="Ends">
        <PropList>
          {end(tunnel.parent_id, 'Router')}
          {end(tunnel.child_id, 'Far end')}
        </PropList>
        {markPosition && <p className="topology-panel-note">{markPosition}</p>}
        {mapNote && <p className="topology-panel-note">{mapNote}</p>}
        {!tunnel.resolved && tunnel.reason && (
          <p className="topology-tunnel-reason"><strong>Why unresolved:</strong> {tunnel.reason}.</p>
        )}
      </PanelSection>
      <PanelSection title="Evidence">
        <p className="topology-tunnel-verdict">
          <TunnelSample resolved={tunnel.resolved} />
          <span>{tunnel.resolved ? 'Inferred from WireGuard state' : 'Far end not known'}</span>
        </p>
        <p className="topology-panel-note">
          Not a measured connection: {nameOf(tunnel.parent_id)}'s WireGuard configuration and runtime state say this peer
          exists, and a handshake is not proof the tunnel carries traffic.
        </p>
        <ul className="topology-evidence-list">
          {tunnel.evidence.map((evidence, index) => (
            <li key={`${evidence.kind}-${index}`}>
              <span className="topology-evidence-kind">{tunnelEvidenceWords[evidence.kind] ?? evidence.kind}</span>
              <span className="topology-evidence-source">
                via {evidence.source}{evidence.device_id != null ? ` on ${nameOfDevice(evidence, tunnel, nameOf)}` : ''}
              </span>
              <span className="topology-evidence-detail">{evidenceLine(evidence)}</span>
            </li>
          ))}
        </ul>
      </PanelSection>
      <PanelSection title="Tunnel">
        <PropList>
          <PropRow label="Interface">{tunnel.parent_port}</PropRow>
          <PropRow label="Peer" copy><span className="topology-mono">{String(peer.public_key ?? '')}</span></PropRow>
          <PropRow label="Latest handshake">
            {handshake > 0 ? dateTimeMs(handshake * 1000) : 'Never'}
          </PropRow>
          <PropRow label="Read"><Age ms={tunnel.last_seen} now={now} /></PropRow>
        </PropList>
      </PanelSection>
    </PropertyPanel>
  )
}

function nameOfDevice(evidence: TopologyEvidence, tunnel: TopologyTunnel, nameOf: (id: string) => string) {
  if (evidence.device_id === tunnel.parent_device_id) return nameOf(tunnel.parent_id)
  return tunnel.resolved ? nameOf(tunnel.child_id) : `device ${evidence.device_id}`
}
