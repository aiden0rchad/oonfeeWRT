import type { ReactNode } from 'react'
import type { TopologyEvidence, TopologyTunnel, TopologyWireGuardState } from '../lib/api'
import { PanelSection, PropertyPanel, PropList, PropRow } from '../components/PropertyPanel'
import { Age } from '../components/Quantity'
import { dateTimeMs, decimal } from '../lib/format'

/**
 * WireGuard tunnels on the topology (Phases 34 and 41). A tunnel is a WireGuard peer of one router: drawn to the far
 * end only when the controller named it by evidence (another adopted router whose own interface key is the peer's
 * key, or a client the router's own neighbour table confirms at a LAN endpoint), otherwise a leaf marked unresolved,
 * with the reason. It is never part of the tree, never measured: a peer is configuration and runtime state, and a
 * handshake is not proof the tunnel carries traffic.
 */

/** The words for each kind of tunnel evidence, in the order the panel lists them. */
export const tunnelEvidenceWords: Record<string, string> = {
  wireguard_peer: 'WireGuard peer, read from the router',
  tunnel_public_key: "The peer's key is the far router's own interface key",
  tunnel_endpoint_address: "Endpoint is an adopted router's address",
  tunnel_allowed_ip: "Allowed IP is an adopted router's tunnel address",
  tunnel_reverse_peer: "The far router lists this router's own key back",
  tunnel_client_address: 'LAN host seen at the endpoint address. The owner of the peer key is unknown.',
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
  const blocked = states.filter((state) => state.state === 'unavailable' || state.routes_reason || state.keys_reason)
  const quiet = states.filter((state) => state.state === 'absent' || state.state === 'no_peers' || state.state === 'not_read')
  // Four kinds of router, each counted apart: one whose peer read found none (no peers to miss, whatever its route
  // read said); one whose peers were read but not their endpoints and allowed IPs (peers the map leaves out); one
  // whose read failed (peers nobody saw); and one not read yet, paused or not adopted (not known either way).
  const empty = states.filter((state) => state.state === 'absent' || state.state === 'no_peers').length
  const failed = states.filter((state) => state.state === 'unavailable').length
  const pending = states.filter((state) => state.state === 'not_read').length
  const routeless = states.filter((state) => state.routes_reason && state.state === 'peers').length
  const unchecked = failed + pending + routeless
  // Shown whenever some router's tunnels or own keys are missing, a read still pending included: the gap is said,
  // never hidden.
  if (tunnels.length === 0 && unchecked === 0 && blocked.length === 0) return null
  const resolved = tunnels.filter((tunnel) => tunnel.resolved).length
  const routers = (count: number) => `${decimal(count)} ${count === 1 ? 'router' : 'routers'}`
  const missing = [
    ...(routeless > 0 ? [`peers were read on ${routers(routeless)} but are left off the map, because their endpoints and allowed IPs could not be read`] : []),
    ...(failed > 0 ? [`${routers(failed)} ${failed === 1 ? 'has' : 'have'} no current WireGuard read (a failed or expired read), so ${failed === 1 ? 'its' : 'their'} peers are missing`] : []),
    ...(pending > 0 ? [`${routers(pending)} ${pending === 1 ? 'is' : 'are'} not read (paused, not adopted, or not read since the controller started), so ${pending === 1 ? 'its' : 'their'} peers are not known`] : []),
  ].join('; ')
  const none = [...(empty > 0 ? [`${routers(empty)} ${empty === 1 ? 'has' : 'have'} no peers`] : []), ...(missing ? [missing] : [])].join('; ')
  return (
    <section className="topology-tunnels" aria-labelledby="topology-tunnels-title">
      <div className="topology-tunnels-head">
        <h2 id="topology-tunnels-title">WireGuard tunnels</h2>
        <span className="topology-note">
          {tunnels.length === 0 && failed === states.length
            ? 'No router has a current WireGuard reading, so no tunnel can be shown. Each router below says why.'
            : tunnels.length === 0
              ? `No tunnel can be shown: ${none}.`
              : <>
                {decimal(tunnels.length)} {tunnels.length === 1 ? 'peer' : 'peers'}, {decimal(resolved)} named as an adopted router by its key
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
          // Each gap on its own line: a router whose route reads and own-key read both failed says both.
          const gaps: [string, string][] = state.state === 'unavailable'
            ? [[stateWords.unavailable, state.reason ?? '']]
            : [
              ...(state.routes_reason ? [['Tunnels not drawn', state.routes_reason] as [string, string]] : []),
              ...(state.keys_reason ? [['Own keys not read', state.keys_reason] as [string, string]] : []),
            ]
          return (
            <li key={`state-${state.device_id}`}>
              <span className="topology-tunnel-router">{node ? nameOf(node) : `Device ${state.device_id}`}</span>
              <div className="topology-tunnel-gaps">
                {gaps.map(([title, why]) => (
                  <p key={title} className="topology-tunnel-blocked"><strong>{title}</strong>{' '}{why}</p>
                ))}
              </div>
            </li>
          )
        })}
      </ul>
      {quiet.length > 0 && (
        <p className="topology-note">
          {quiet.map((state) => {
            const node = deviceNode(state.device_id)
            // A router not read says why (paused, not adopted, not read yet) in the controller's own words.
            return `${node ? nameOf(node) : `Device ${state.device_id}`}: ${state.state === 'not_read' && state.reason
              ? state.reason.replace(/\.$/, '') : (stateWords[state.state] ?? state.state).toLowerCase()}`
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
          ? <button type="button" className="topology-text-button topology-tunnel-end-button" onClick={open}><span>{name}</span></button>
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
          <span>{!tunnel.resolved ? 'Far end not known'
            : tunnel.evidence.some((evidence) => evidence.kind === 'tunnel_public_key') ? "Named by the far router's own key"
              : 'Inferred from WireGuard state'}</span>
        </p>
        <p className="topology-panel-note">
          Not a measured connection: {nameOf(tunnel.parent_id)}'s WireGuard configuration and runtime state say this peer
          exists, and a handshake is not proof the tunnel carries traffic.
        </p>
        <ul className="topology-evidence-list">
          {/* The key match names the far end, so it leads; the rest support it, in the order given. */}
          {[...tunnel.evidence].sort((a, b) => Number(b.kind === 'tunnel_public_key') - Number(a.kind === 'tunnel_public_key')).map((evidence, index) => (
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
