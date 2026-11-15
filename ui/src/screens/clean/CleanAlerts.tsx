import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from '../../lib/api'
import type { Device } from '../../lib/api'
import type { AlertCondition, AlertResponse } from '../../lib/alerts'
import { Banner, Button, PageHeader, Status, Unknown } from '../../components/ui'
import { decimal, measure } from '../../lib/format'
import { Age } from '../../components/Quantity'
import './clean.css'

const conditionLabel: Record<AlertCondition, string> = {
  device_offline: 'Device offline',
  wan_latency: 'High WAN latency',
  wan_loss: 'WAN packet loss',
}
const unit: Record<AlertCondition, string> = { device_offline: '', wan_latency: 'ms', wan_loss: '%' }

/** Read-only alerts overview. Rules, delivery settings and incidents are only
 *  managed in the Full view; this screen never calls a mutating endpoint. */
export function CleanAlerts({ devices, onShowFull }: { devices: Device[]; onShowFull: () => void }) {
  const [data, setData] = useState<AlertResponse | null>(null)
  const [now, setNow] = useState(() => Date.now() / 1000)
  const [loadError, setLoadError] = useState('')
  const generation = useRef(0)
  const request = useRef<AbortController | null>(null)

  const refresh = useCallback(async () => {
    const revision = ++generation.current
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    try {
      const result = await api.alerts(controller.signal)
      if (revision !== generation.current) return
      setData(result)
      setLoadError('')
    } catch (cause) {
      if (revision === generation.current && !controller.signal.aborted) setLoadError(cause instanceof Error ? cause.message : String(cause))
    }
  }, [])
  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => { setNow(Date.now() / 1000); void refresh() }, 30_000)
    return () => { clearInterval(timer); generation.current++; request.current?.abort() }
  }, [refresh])

  const firing = (data?.rules ?? []).filter((rule) => rule.state === 'firing')
  const open = (data?.incidents ?? []).filter((incident) => incident.state === 'firing')
  // The server lists only the newest incidents but counts every open one. When
  // the count is larger than the rows shown, the rest exist and cannot be listed.
  const openTotal = Math.max(data?.counts?.open_incidents ?? 0, open.length)
  const hiddenOpen = openTotal - open.length
  const evaluationStale = data?.evaluated_at != null && (now - data.evaluated_at > 180 || data.evaluated_at - now > 60)
  const deviceName = (id: number) => devices.find((device) => device.id === id)?.name || `Device ${id}`

  return <div className="clean-page clean-alerts">
    <PageHeader purpose="What needs attention right now."
      actions={<Button onClick={onShowFull}>Manage rules</Button>} />
    {loadError && <div role="alert"><Banner tone="critical">Alerts could not refresh: {loadError}{data && '. Last successful state remains visible.'}</Banner></div>}
    {!data && !loadError && <div className="clean-empty" role="status">Loading alerts…</div>}
    {data && <>
      {data.delivery.last_error && <div role="alert"><Banner tone="critical">Delivery needs attention: {data.delivery.last_error}</Banner></div>}
      {(data.evaluated_at == null || evaluationStale) && <p className="clean-hint" role="status">{data.evaluated_at == null
        ? 'Waiting for the first rule evaluation. Stored rule state is not a new check.'
        : 'Rule evaluation is not recent. These are retained states, not current health confirmation. Check the controller process and refresh.'}</p>}

      <div className="clean-alerts-grid">
      <section className="clean-section" aria-labelledby="clean-alerts-firing">
        <h2 id="clean-alerts-firing">Firing now ({decimal(firing.length)})</h2>
        {firing.length === 0 ? <p className="clean-empty">No rules are firing</p> : <ul className="clean-list">
          {firing.map((rule) => <li className="clean-item" key={rule.id}>
            <div className="clean-row">
              <span className="clean-row-main">
                <span className="clean-row-status"><Status value="firing" /></span>{' '}
                <strong className="clean-row-name">{rule.name}</strong>
              </span>{' '}
              <span className="clean-row-meta">
                <span>{deviceName(rule.device_id)}</span>{' '}
                <span>{conditionLabel[rule.condition] ?? rule.condition}</span>{' '}
                <span><Age seconds={rule.since} prefix="Since " /></span>
                {rule.condition !== 'device_offline' && <>{' '}<span>Value {rule.value == null ? <Unknown why="No measurement is recorded for this rule" /> : measure(rule.value, unit[rule.condition])}</span></>}
              </span>
            </div>
          </li>)}
        </ul>}
      </section>

      <section className="clean-section" aria-labelledby="clean-alerts-incidents">
        <h2 id="clean-alerts-incidents">Open incidents ({decimal(openTotal)})</h2>
        {hiddenOpen > 0 && <p className="clean-hint" role="status">
          {decimal(hiddenOpen)} more open incident{hiddenOpen === 1 ? ' is' : 's are'} not in the newest 100 shown here.
          Use Manage rules to see the full incident history.
        </p>}
        {open.length === 0 ? (hiddenOpen === 0 && <p className="clean-empty">No open incidents</p>) : <ul className="clean-list">
          {open.map((incident) => <li className="clean-item" key={incident.id}>
            <div className="clean-row">
              <span className="clean-row-main">
                <span className="clean-row-status"><Status value="open" /></span>{' '}
                <strong className="clean-row-name">{incident.rule_name}</strong>
              </span>{' '}
              <span className="clean-row-meta">
                <span>{incident.device_name}</span>{' '}
                <span><Age seconds={incident.started_at} prefix="Started " /></span>{' '}
                <span>Delivery: {incident.delivery_state.replaceAll('_', ' ')}</span>
                {incident.delivery_error && <>{' '}<span>{incident.delivery_error}</span></>}
              </span>
            </div>
          </li>)}
        </ul>}
      </section>

      <section className="clean-section clean-alerts-delivery" aria-labelledby="clean-alerts-delivery">
        <h2 id="clean-alerts-delivery">Notification delivery</h2>
        <dl className="clean-summary">
          <div><dt>Configured</dt><dd>{data.delivery.configured ? 'Yes' : 'No'}</dd></div>
          <div><dt>Destination</dt><dd>{data.delivery.configured && data.delivery.host ? data.delivery.host : 'Not configured'}</dd></div>
          <div><dt>Last successful delivery</dt><dd><Age seconds={data.delivery.last_success_at} /></dd></div>
        </dl>
      </section>
      </div>
    </>}
  </div>
}
