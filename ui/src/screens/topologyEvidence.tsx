import type { TopologyEdge } from '../lib/api'

/** The map's words and line samples for a link's confidence and medium, shared by the map, the table and the rack. */

export type Confidence = TopologyEdge['confidence']

export const confidenceWords: Record<Confidence, string> = {
  measured: 'Measured', inferred: 'Inferred', ambiguous: 'Ambiguous', pinned: 'Pinned by operator',
}

export const mediumWords: Record<TopologyEdge['medium'], string> = {
  wired: 'Wired', wireless: 'Wireless', mesh: 'Mesh', uplink: 'Uplink', unknown: 'Unknown',
}

/** The drawn sample of a line style, for the legend, the table and the link panel. */
export function LineSample({ confidence }: { confidence: Confidence }) {
  return (
    <svg className="topology-line-sample" data-confidence={confidence} width="24" height="8" viewBox="0 0 24 8" aria-hidden="true" focusable="false">
      <line x1="1" y1="4" x2="23" y2="4" />
    </svg>
  )
}

export function Evidence({ confidence }: { confidence: Confidence }) {
  return <span className="topology-evidence"><LineSample confidence={confidence} />{confidenceWords[confidence]}</span>
}
