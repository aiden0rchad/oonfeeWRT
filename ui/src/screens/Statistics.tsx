import { useEffect, useMemo, useState } from 'react'
import type { ReactNode } from 'react'
import { TimeChart, alignChartPoints } from '../components/Chart'
import { Button, DetailsPopover } from '../components/ui'
import { Age, Quantity } from '../components/Quantity'
import { RangeControl, useRangeParam } from '../components/RangeControl'
import type { RangeOption } from '../components/RangeControl'
import { axisPercent, dbm, decimal, latency, loadAverage, percent, rateFromBytes, temperature, volume } from '../lib/format'
import { NARROW_QUERY, useMedia } from '../lib/media'
import { api } from '../lib/api'
import type { Dashboard, Device, Point, Series } from '../lib/api'
import { StateLine } from './InsightsState'
import { SpeedHistory } from './SpeedHistory'
import './Statistics.css'

type RangeID = '6h' | '24h' | '7d' | '30d'
type MetricGroup = 'system' | 'interface' | 'radio'

interface MetricPresentation {
  label: string
  /** What the series measures: the first line of the chart's "What is this?". */
  note: string
  /** The axis labels; given the tick spacing. */
  format: (value: number, step?: number) => string
  /** The latest value in the header, where it differs from the axis (4.9: loss with one decimal). */
  reading?: (value: number) => string
  bounds?: readonly [number, number]
  minSpan?: number
  /** Rates, loss and shares start at zero; latency may start above it with a break mark. */
  floor?: 'zero' | 'break'
  ceiling?: number
  /** Collected only in the focused polling tier, so history can be sparse. */
  focused?: boolean
}

interface SeriesQuery extends MetricPresentation {
  id: string
  deviceID: number
  kind: string
  key: string
  group?: MetricGroup
}

interface LoadedSeries {
  data?: Series
  range?: RangeID
  window?: readonly [number, number]
  error?: string
}

const ranges = [
  { id: '6h', short: '6 h', label: '6 hours', seconds: 6 * 60 * 60 },
  { id: '24h', short: '24 h', label: '24 hours', seconds: 24 * 60 * 60 },
  { id: '7d', short: '7 d', label: '7 days', seconds: 7 * 24 * 60 * 60 },
  { id: '30d', short: '30 d', label: '30 days', seconds: 30 * 24 * 60 * 60 },
] as const satisfies readonly (RangeOption<RangeID> & { seconds: number })[]

/** The page reloads its stored history this often; a reading older than twice this (or two buckets) is stale (4.10). */
const REFRESH_SECONDS = 5 * 60

const share = { format: axisPercent, reading: (value: number) => percent(value), bounds: [0, 100], minSpan: 1, floor: 'zero', ceiling: 100 } as const
const fraction = { ...share, reading: (value: number) => percent(value, 1) } as const

const presentations: Record<string, MetricPresentation> = {
  iface_rx_bps: {
    label: 'Download traffic',
    note: 'Data received per second on the selected interface, in bits per second.',
    format: rateFromBytes,
    bounds: [0, Number.MAX_VALUE],
    floor: 'zero',
  },
  iface_tx_bps: {
    label: 'Upload traffic',
    note: 'Data transmitted per second on the selected interface, in bits per second.',
    format: rateFromBytes,
    bounds: [0, Number.MAX_VALUE],
    floor: 'zero',
  },
  site_wan_latency_ms: {
    label: 'ICMP latency',
    note: 'Round-trip ICMP latency from the selected gateway to the fixed target.',
    format: latency,
    bounds: [0, Number.MAX_VALUE],
    floor: 'break',
  },
  site_wan_loss_pct: {
    label: 'ICMP loss',
    note: 'ICMP packet loss from the selected gateway to the fixed target.',
    ...fraction,
  },
  sys_load1: {
    label: 'Load average',
    note: 'One-minute device load average.',
    format: loadAverage,
    bounds: [0, Number.MAX_VALUE],
    floor: 'zero',
  },
  sys_cpu_pct: {
    label: 'CPU in use',
    note: 'Busy over total time across all cores, from the change between two /proc/stat readings. A poll right after a restart, a counter reset or a gap adds no point.',
    ...share,
  },
  sys_temp_c: {
    label: 'Temperature',
    note: 'The hottest valid thermal zone the device reports at each poll, in degrees Celsius. A poll with no sensor, a refused read or no valid zone adds no point.',
    format: (value) => temperature(value),
    bounds: [-40, 150],
    minSpan: 2,
    floor: 'break',
  },
  sys_mem_pct: {
    label: 'Memory in use',
    note: 'Device memory in use, using the kernel available-memory figure when reported.',
    ...share,
  },
  sys_mem_used: {
    label: 'Memory in use',
    note: 'Bytes of device memory in use.',
    format: volume,
    bounds: [0, Number.MAX_VALUE],
    floor: 'zero',
  },
  radio_utilization_pct: { label: 'Radio utilization', note: 'Stable-radio utilization reported by the device.', ...share, focused: true },
  radio_interference_pct: { label: 'Radio interference', note: 'Interference reported for the stable radio.', ...share, focused: true },
  radio_rx_airtime_pct: { label: 'Receive airtime', note: 'Receive airtime reported for the stable radio.', ...share, focused: true },
  radio_tx_airtime_pct: { label: 'Transmit airtime', note: 'Transmit airtime reported for the stable radio.', ...share, focused: true },
  radio_retry_delta_pct: {
    label: 'Radio retries',
    note: 'Transmit retries divided by packets over each observation interval.',
    ...fraction,
    focused: true,
  },
  radio_tx_fail_delta_pct: {
    label: 'Radio transmit failures',
    note: 'Transmit failures divided by packets over each observation interval.',
    ...fraction,
    focused: true,
  },
  radio_signal_avg_dbm: {
    label: 'Average client signal',
    note: 'Mean signal of stations associated with the stable radio; absent with no measured stations.',
    format: dbm,
    focused: true,
  },
}

const radioKinds = [
  'radio_utilization_pct',
  'radio_interference_pct',
  'radio_rx_airtime_pct',
  'radio_tx_airtime_pct',
  'radio_retry_delta_pct',
  'radio_tx_fail_delta_pct',
  'radio_signal_avg_dbm',
] as const

const emptySeriesCatalog: Record<string, string[]> = {}

export function Statistics() {
  const [dashboard, setDashboard] = useState<Dashboard | null>(null)
  const [devices, setDevices] = useState<Device[] | null>(null)
  const [dashboardError, setDashboardError] = useState('')
  const [devicesError, setDevicesError] = useState('')
  const [coreLoading, setCoreLoading] = useState(true)
  const [range, setRange] = useRangeParam(ranges, '6h')
  const [revision, setRevision] = useState(0)
  const [selectedDeviceID, setSelectedDeviceID] = useState<number | null>(null)
  const [catalogState, setCatalogState] = useState<{
    deviceID: number
    series: Record<string, string[]>
  } | null>(null)
  const [catalogError, setCatalogError] = useState('')
  const [catalogLoading, setCatalogLoading] = useState(false)
  const [selectedInterface, setSelectedInterface] = useState('')
  const [selectedRadio, setSelectedRadio] = useState('')
  const [themeRevision, setThemeRevision] = useState(0)
  const narrow = useMedia(NARROW_QUERY)

  useEffect(() => {
    let active = true
    setCoreLoading(true)
    const controller = new AbortController()
    Promise.allSettled([api.dashboard(controller.signal), api.devices(controller.signal)]).then((results) => {
      if (!active) return
      const [dashboardResult, devicesResult] = results
      if (dashboardResult.status === 'fulfilled') {
        setDashboard(dashboardResult.value)
        setDashboardError('')
      } else {
        setDashboardError(errorText(dashboardResult.reason))
      }
      if (devicesResult.status === 'fulfilled') {
        setDevices(devicesResult.value.devices)
        setDevicesError('')
      } else {
        setDevicesError(errorText(devicesResult.reason))
      }
      setCoreLoading(false)
    })
    return () => {
      active = false
      controller.abort()
    }
  }, [revision])

  useEffect(() => {
    const timer = window.setInterval(() => setRevision((value) => value + 1), REFRESH_SECONDS * 1000)
    return () => window.clearInterval(timer)
  }, [])

  useEffect(() => {
    const observer = new MutationObserver(() => setThemeRevision((value) => value + 1))
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
    return () => observer.disconnect()
  }, [])

  const gatewayID = dashboard?.wan.gateway?.device_id ?? null
  useEffect(() => {
    if (!devices) return
    setSelectedDeviceID((current) => {
      if (current != null && devices.some((device) => device.id === current)) return current
      if (gatewayID != null && devices.some((device) => device.id === gatewayID)) return gatewayID
      return devices[0]?.id ?? null
    })
  }, [devices, gatewayID])

  useEffect(() => {
    if (selectedDeviceID == null) {
      setCatalogState(null)
      setCatalogError('')
      setCatalogLoading(false)
      return
    }
    let active = true
    setCatalogLoading(true)
    api.deviceSeries(selectedDeviceID).then((result) => {
      if (!active) return
      setCatalogState({ deviceID: selectedDeviceID, series: result.series })
      setCatalogError('')
    }).catch((reason: unknown) => {
      if (active) setCatalogError(errorText(reason))
    }).finally(() => {
      if (active) setCatalogLoading(false)
    })
    return () => { active = false }
  }, [selectedDeviceID, revision])

  const catalog = catalogState?.deviceID === selectedDeviceID ? catalogState.series : emptySeriesCatalog
  const interfaceKeys = useMemo(
    () => uniqueKeys(catalog.iface_rx_bps, catalog.iface_tx_bps),
    [catalog.iface_rx_bps, catalog.iface_tx_bps],
  )
  const radioKeys = useMemo(
    () => uniqueKeys(...radioKinds.map((kind) => catalog[kind])),
    [catalog],
  )

  useEffect(() => {
    const gatewayKey = selectedDeviceID === gatewayID ? dashboard?.wan.gateway?.series_key : null
    setSelectedInterface((current) => interfaceKeys.includes(current)
      ? current
      : gatewayKey && interfaceKeys.includes(gatewayKey)
        ? gatewayKey
        : interfaceKeys[0] ?? '')
  }, [interfaceKeys, selectedDeviceID, gatewayID, dashboard?.wan.gateway?.series_key])

  useEffect(() => {
    setSelectedRadio((current) => radioKeys.includes(current) ? current : radioKeys[0] ?? '')
  }, [radioKeys])

  const wanQueries = useMemo(() => buildWANQueries(dashboard), [dashboard])
  const deviceQueries = useMemo(
    () => buildDeviceQueries(selectedDeviceID, catalog, selectedInterface, selectedRadio),
    [selectedDeviceID, catalog, selectedInterface, selectedRadio],
  )
  const wanSeries = useSeriesQueries(wanQueries, range, revision)
  const deviceSeries = useSeriesQueries(deviceQueries, range, revision)
  const selectedDevice = devices?.find((device) => device.id === selectedDeviceID) ?? null
  const refreshing = coreLoading || catalogLoading || wanSeries.loading || deviceSeries.loading
  const currentRange = ranges.find((option) => option.id === range)!
  const target = dashboard?.wan.target || '1.1.1.1'
  const refresh = () => setRevision((value) => value + 1)
  const chartHeight = narrow ? 160 : 176
  const chartProps = { requestedRange: range, themeRevision, height: chartHeight }

  return (
    <div className="insights-page statistics-page">
      <div className="insights-toolbar" role="group" aria-label="Statistics controls">
        <RangeControl label="Statistics time range" options={ranges} value={range} onChange={setRange} />
        <div className="insights-toolbar-end">
          <Button disabled={refreshing} onClick={refresh}>{refreshing ? 'Refreshing…' : 'Refresh'}</Button>
        </div>
      </div>

      <div className="insights-caveat">
        <span>Blank intervals are missing observations, not zero traffic or downtime.</span>
        <DetailsPopover triggerLabel="Why?" triggerAriaLabel="Why? About these charts" openTriggerAriaLabel="Why? About these charts"
          title="About these charts" className="insights-why" panelClassName="insights-why-panel">
          <p>
            Charts show stored observations, not a continuous recording. A new or recently restarted controller may
            have only a short stretch of history. Blank intervals mean no stored measurement—not zero traffic or a
            confirmed outage.
          </p>
          <p>
            Keep the controller running and its devices reachable to build history. Allow a complete five-minute
            interval and the next storage flush; Refresh only reads saved data. If an expected metric stays empty,
            check the device&apos;s connection and capability details. Some sources need focused collection or are not
            exposed by the device. Past gaps cannot be filled retrospectively.
          </p>
          <p>
            Lines show averages, the tinted band keeps the measured minimum and maximum of each interval, and a lone
            dot is an isolated sample. Missing intervals are never joined by a line. Rates, loss and shares start at
            zero; an axis that starts above zero has a break mark at its foot.
          </p>
          <p>Stored rollups only: viewing this page does not focus devices or raise their polling rate.</p>
          <p>
            Traffic is read only from the selected gateway&apos;s exact default-route interface. ICMP measures
            reachability to {target} from that gateway; it is not a claim about ISP or gateway uptime. Missing buckets
            remain missing and are never converted to zero.
          </p>
          <p>
            Only catalogued series are requested. Interface names and stable radio keys come from each device&apos;s
            stored series inventory; this page does not infer, merge, or total them.
          </p>
        </DetailsPopover>
      </div>

      {dashboardError && <StateLine tone={dashboard ? 'warning' : 'critical'} onRetry={refresh}>
        Dashboard sources could not refresh: {dashboardError}.
        {dashboard && ' Showing the last successful gateway selection.'}
      </StateLine>}
      {devicesError && <StateLine tone={devices ? 'warning' : 'critical'} onRetry={refresh}>
        Device inventory could not refresh: {devicesError}.
        {devices && ' Showing the last successful inventory.'}
      </StateLine>}

      <section className="statistics-section" aria-labelledby="statistics-internet-title">
        <div className="statistics-section-heading">
          <h2 id="statistics-internet-title">Internet history</h2>
          <p>
            {dashboard?.wan.gateway
              ? `${dashboard.wan.gateway.name} · ${dashboard.wan.gateway.route_interface || 'route interface unavailable'} · ${currentRange.label}`
              : `Selected managed gateway · ${currentRange.label}`}
          </p>
        </div>

        {!dashboard && coreLoading && <p className="statistics-empty" role="status">Loading gateway telemetry…</p>}
        {dashboard && !dashboard.wan.gateway && (
          <p className="statistics-empty">
            No managed gateway has current default-route evidence. WAN history is unavailable until the controller can
            select one without guessing.
          </p>
        )}
        {dashboard?.wan.gateway && (
          <>
            {!dashboard.wan.gateway.series_key && (
              <p className="statistics-empty">
                WAN throughput is unavailable because the route-interface name does not exactly match stored interface
                series. ICMP history remains independent and is shown below.
              </p>
            )}
            {wanSeries.failures > 0 && <StateLine tone="warning" onRetry={refresh}>
              {wanSeries.failures} Internet metric {wanSeries.failures === 1 ? 'request' : 'requests'} failed.
              Successful series are current; failed series retain and label their last response when available.
            </StateLine>}
            <div className="statistics-chart-grid">
              {wanQueries.filter((query) => query.kind !== 'site_wan_up').map((query) => (
                <MetricChart key={query.id} query={query} loaded={wanSeries.results[query.id]} loading={wanSeries.loading}
                  {...chartProps} level={3} />
              ))}
            </div>
            <ReachabilityStrip
              loaded={wanSeries.results['wan:reachability']}
              requestedRange={range}
              loading={wanSeries.loading}
              target={target}
            />
          </>
        )}
      </section>

      <SpeedHistory revision={revision} />

      <section className="statistics-section" aria-labelledby="statistics-device-title">
        <div className="statistics-section-heading">
          <h2 id="statistics-device-title">Device history</h2>
          <p>{selectedDevice ? `${selectedDevice.name || selectedDevice.mac} · ${selectedDevice.status}` : 'Select a device with stored telemetry'}</p>
        </div>

        <div className="statistics-dimension-controls">
          <label className="statistics-select-control">
            <span>Device</span>
            <select aria-label="Device" value={selectedDeviceID ?? ''} disabled={!devices?.length}
              onChange={(event) => setSelectedDeviceID(Number(event.target.value))}>
              {!devices?.length && <option value="">No devices available</option>}
              {devices?.map((device) => (
                <option key={device.id} value={device.id}>{device.name || device.mac}</option>
              ))}
            </select>
          </label>
          {selectedDeviceID != null && !(catalogLoading && catalogState?.deviceID !== selectedDeviceID) && <>
            <label className="statistics-select-control">
              <span>Interface</span>
              <select aria-label="Interface" value={selectedInterface} disabled={interfaceKeys.length === 0}
                onChange={(event) => setSelectedInterface(event.target.value)}>
                {interfaceKeys.length === 0 && <option value="">No stored interface series</option>}
                {interfaceKeys.map((key) => <option key={key} value={key}>{key}</option>)}
              </select>
            </label>
            <label className="statistics-select-control">
              <span>Radio</span>
              <select aria-label="Radio" value={selectedRadio} disabled={radioKeys.length === 0}
                onChange={(event) => setSelectedRadio(event.target.value)}>
                {radioKeys.length === 0 && <option value="">No stored radio series</option>}
                {radioKeys.map((key) => <option key={key} value={key}>{key}</option>)}
              </select>
            </label>
          </>}
        </div>

        {catalogError && <StateLine tone={catalogState?.deviceID === selectedDeviceID ? 'warning' : 'critical'} onRetry={refresh}>
          Metric catalog could not refresh: {catalogError}.
          {catalogState?.deviceID === selectedDeviceID && ' Showing the last successful catalog.'}
        </StateLine>}
        {deviceSeries.failures > 0 && <StateLine tone="warning" onRetry={refresh}>
          {deviceSeries.failures} device metric {deviceSeries.failures === 1 ? 'request' : 'requests'} failed.
          Successful series are current; failed series retain and label their last response when available.
        </StateLine>}

        {selectedDeviceID == null ? (
          <p className="statistics-empty">No adopted devices are available.</p>
        ) : catalogLoading && catalogState?.deviceID !== selectedDeviceID ? (
          <p className="statistics-empty" role="status">Discovering stored series for this device…</p>
        ) : deviceQueries.length === 0 ? (
          <p className="statistics-empty">
            No stored system, interface, or stable-radio series are discoverable for this device. This is missing
            evidence, not a zero reading.
          </p>
        ) : (
          (['system', 'interface', 'radio'] as const).map((group) => {
            const queries = deviceQueries.filter((query) => query.group === group)
            if (queries.length === 0) return null
            return (
              <div className="statistics-metric-group" key={group}>
                <h3>{group === 'system' ? 'System' : group === 'interface' ? `Interface · ${selectedInterface}` : `Radio · ${selectedRadio}`}</h3>
                <div className="statistics-chart-grid">
                  {queries.map((query) => (
                    <MetricChart key={query.id} query={query} loaded={deviceSeries.results[query.id]} loading={deviceSeries.loading}
                      {...chartProps} level={4} />
                  ))}
                </div>
              </div>
            )
          })
        )}
        {selectedDeviceID != null && catalogState?.deviceID === selectedDeviceID && !catalogError && !catalog.sys_temp_c?.includes('') && (
          <p className="statistics-empty">{temperatureStatus(selectedDevice)}</p>
        )}
      </section>
    </div>
  )
}

/** Why the selected device has no stored temperature series, from its last poll. Never a 0 °C. */
function temperatureStatus(device: Device | null): string {
  const v = device?.vitals
  if (v?.temp_state === 'unavailable') return `Temperature: none stored. The latest poll says: ${v.temp_reason || 'the router gave no usable temperature'}.`
  if (v?.temp_state === 'waiting') return 'Temperature: none stored yet. The thermal zones were just listed; the first reading follows on the next poll.'
  if (v?.temp_state === 'measured') return 'Temperature: none stored yet. The first five-minute bucket appears once it closes.'
  return 'Temperature: none stored, and the latest poll did not read one.'
}

function buildWANQueries(dashboard: Dashboard | null): SeriesQuery[] {
  const gateway = dashboard?.wan.gateway
  if (!gateway) return []
  const target = dashboard.wan.target || '1.1.1.1'
  const queries: SeriesQuery[] = []
  if (gateway.series_key) {
    queries.push(query('wan:download', gateway.device_id, 'iface_rx_bps', gateway.series_key))
    queries.push(query('wan:upload', gateway.device_id, 'iface_tx_bps', gateway.series_key))
  }
  queries.push({ ...query('wan:latency', gateway.device_id, 'site_wan_latency_ms', ''), note: `Round-trip ICMP latency from the selected gateway to ${target}.` })
  queries.push({ ...query('wan:loss', gateway.device_id, 'site_wan_loss_pct', ''), note: `ICMP packet loss from the selected gateway to ${target}.` })
  queries.push({
    id: 'wan:reachability',
    deviceID: gateway.device_id,
    kind: 'site_wan_up',
    key: '',
    label: 'ICMP reachability',
    note: 'Whether the fixed ICMP target replied in each stored bucket.',
    format: (value) => value >= 0.5 ? 'Reachable' : 'Unreachable',
    bounds: [0, 1],
  })
  return queries
}

function buildDeviceQueries(
  deviceID: number | null,
  catalog: Record<string, string[]>,
  interfaceKey: string,
  radioKey: string,
): SeriesQuery[] {
  if (deviceID == null) return []
  const queries: SeriesQuery[] = []
  const has = (kind: string, key: string) => catalog[kind]?.includes(key) ?? false
  if (has('sys_cpu_pct', '')) queries.push({ ...query(`device:${deviceID}:cpu`, deviceID, 'sys_cpu_pct', ''), group: 'system' })
  if (has('sys_temp_c', '')) queries.push({ ...query(`device:${deviceID}:temp`, deviceID, 'sys_temp_c', ''), group: 'system' })
  if (has('sys_load1', '')) queries.push({ ...query(`device:${deviceID}:load`, deviceID, 'sys_load1', ''), group: 'system' })
  const memoryKind = has('sys_mem_pct', '') ? 'sys_mem_pct' : has('sys_mem_used', '') ? 'sys_mem_used' : ''
  if (memoryKind) queries.push({ ...query(`device:${deviceID}:memory`, deviceID, memoryKind, ''), group: 'system' })
  if (interfaceKey && has('iface_rx_bps', interfaceKey)) {
    queries.push({ ...query(`device:${deviceID}:interface:rx:${interfaceKey}`, deviceID, 'iface_rx_bps', interfaceKey, 'Receive traffic'), group: 'interface' })
  }
  if (interfaceKey && has('iface_tx_bps', interfaceKey)) {
    queries.push({ ...query(`device:${deviceID}:interface:tx:${interfaceKey}`, deviceID, 'iface_tx_bps', interfaceKey, 'Transmit traffic'), group: 'interface' })
  }
  if (radioKey) {
    for (const kind of radioKinds) {
      if (has(kind, radioKey)) {
        queries.push({ ...query(`device:${deviceID}:radio:${kind}:${radioKey}`, deviceID, kind, radioKey), group: 'radio' })
      }
    }
  }
  return queries
}

function query(id: string, deviceID: number, kind: string, key: string, label?: string): SeriesQuery {
  const presentation = presentations[kind]
  if (!presentation) throw new Error(`Statistics presentation is missing for ${kind}`)
  return { id, deviceID, kind, key, ...presentation, label: label ?? presentation.label }
}

function seriesSource(query: SeriesQuery): string {
  return JSON.stringify([query.deviceID, query.kind, query.key])
}

function useSeriesQueries(queries: SeriesQuery[], range: RangeID, revision: number) {
  const [results, setResults] = useState<Record<string, LoadedSeries & { source: string }>>({})
  const [loading, setLoading] = useState(false)

  useEffect(() => {
    if (queries.length === 0) {
      setResults({})
      setLoading(false)
      return
    }
    // Each run owns its responses: a range, source or refresh change ends the
    // run, and whatever it still receives is dropped, so an older request can
    // never overwrite the answer to a newer one.
    let active = true
    const option = ranges.find((item) => item.id === range)!
    const to = Math.floor(Date.now() / 1000)
    const from = to - option.seconds
    setLoading(true)
    Promise.allSettled(queries.map((item) => api.stats(item.kind, item.deviceID, item.key, from, to))).then((settled) => {
      if (!active) return
      setResults((previous) => Object.fromEntries(queries.map((item, index) => {
        const result = settled[index]
        const source = seriesSource(item)
        const retained = previous[item.id]?.source === source ? previous[item.id] : undefined
        return result.status === 'fulfilled'
          ? [item.id, { source, data: result.value, range, window: [from, to] as const }]
          : [item.id, { ...retained, source, error: errorText(result.reason) }]
      })))
      setLoading(false)
    })
    return () => { active = false }
  }, [queries, range, revision])

  // A gateway, interface, or metric kind can change while its display slot
  // stays the same. Never show the old source under the new source's label,
  // including the render before the replacement request starts or settles.
  const currentResults = Object.fromEntries(queries.flatMap((item) => {
    const loaded = results[item.id]
    return loaded?.source === seriesSource(item) ? [[item.id, loaded]] : []
  }))
  return {
    results: currentResults,
    loading,
    failures: Object.values(currentResults).filter((result) => result.error).length,
  }
}

/**
 * A chart's latest reading and its age, right-aligned in its header. The age
 * is the end of the newest stored bucket; past twice the page's refresh
 * interval (or two buckets, for hourly history) it carries the warning dot.
 */
function LatestReading({ text, endsAt, resolution }: { text: string | null; endsAt: number | null; resolution?: Series['resolution'] }) {
  if (text == null || endsAt == null) return <span className="statistics-latest statistics-latest-none">No stored bucket in this range</span>
  const staleAfter = 2 * Math.max(REFRESH_SECONDS, resolutionSeconds(resolution))
  const stale = Date.now() / 1000 - endsAt > staleAfter
  return (
    <span className="statistics-latest">
      <strong className="num"><Quantity text={text} /></strong>
      <span className="statistics-age">
        {stale && <span className="insights-dot" data-tone="warning" aria-hidden="true" />}
        <Age seconds={endsAt} prefix={stale ? 'Updated ' : ''} />
      </span>
    </span>
  )
}

/** The line under a chart's title: history coverage, the range being loaded, and "What is this?". */
function ChartMeta({ coverage, loaded, requestedRange, loading, label, children }: {
  coverage: ReturnType<typeof seriesCoverage>
  loaded?: LoadedSeries
  requestedRange: RangeID
  loading: boolean
  label: string
  children: ReactNode
}) {
  const previousRange = loading && loaded?.range && loaded.range !== requestedRange ? loaded.range : null
  return (
    <div className="statistics-chart-meta">
      <span>{coverageWord(coverage)}</span>
      {previousRange && <span role="status">Loading {rangeName(requestedRange)}; showing {rangeName(previousRange)}</span>}
      {loading && !loaded?.data && <span role="status">Loading stored buckets…</span>}
      <DetailsPopover triggerLabel="What is this?" triggerAriaLabel={`What is this? ${label}`} openTriggerAriaLabel={`What is this? ${label}`}
        title={label} className="insights-why statistics-what" panelClassName="insights-why-panel">
        {children}
        <p>{coverageSentence(coverage)}</p>
      </DetailsPopover>
    </div>
  )
}

function MetricChart({
  query,
  loaded,
  requestedRange,
  loading,
  themeRevision,
  height,
  level,
}: {
  query: SeriesQuery
  loaded?: LoadedSeries
  requestedRange: RangeID
  loading: boolean
  themeRevision: number
  height: number
  level: 3 | 4
}) {
  const points = usablePoints(loaded, query.bounds)
  const chartPoints = loaded?.data && loaded.window ? alignChartPoints(points, loaded.window, loaded.data.resolution) : []
  const coverage = seriesCoverage(loaded, points.length)
  const invalid = Math.max(0, (loaded?.data?.points.length ?? 0) - points.length)
  const latest = points.at(-1)
  const Heading = level === 3 ? 'h3' : 'h4'
  const resolution = loaded?.data?.resolution
  return (
    <article className="statistics-chart">
      <header className="statistics-chart-head">
        <div className="statistics-chart-title">
          <Heading>{query.label}</Heading>
          {query.key && <code>{query.key}</code>}
        </div>
        <LatestReading text={latest ? (query.reading ?? query.format)(latest.avg) : null}
          endsAt={latest ? latest.ts + resolutionSeconds(resolution) : null} resolution={resolution} />
      </header>
      <ChartMeta coverage={coverage} loaded={loaded} requestedRange={requestedRange} loading={loading} label={query.label}>
        <p>{query.note}</p>
        {resolution && <p>{resolution === '1h' ? 'Hourly' : 'Five-minute'} averages; the tinted band is the lowest and highest value within each {resolution === '1h' ? 'hour' : 'interval'}.</p>}
        {query.floor === 'zero' && <p>The axis starts at zero.</p>}
        {query.floor === 'break' && <p>The axis is fitted to the readings; when it starts above zero, a break mark at its foot says so.</p>}
        {query.focused && <p>Collected only while the device is in the focused polling tier, so this history can be sparse; Statistics never raises that polling rate.</p>}
      </ChartMeta>
      {loaded?.error && <StateLine tone="warning">
        Refresh failed: {loaded.error}.{loaded.data && ` Last successful response retained${loaded.range && loaded.range !== requestedRange ? ` (${rangeName(loaded.range)})` : ''}.`}
      </StateLine>}
      <TimeChart
        key={`${query.id}:${themeRevision}`}
        points={chartPoints}
        label={query.label}
        // Ticks use the spacing-aware axis format; the summary prints values as the header does.
        format={(value, step) => step == null ? (query.reading ?? query.format)(value) : query.format(value, step)}
        colour="var(--accent)"
        height={height}
        window={loaded?.window ? [loaded.window[0], loaded.window[1]] : undefined}
        emptyNote={`No stored ${query.label.toLocaleLowerCase()} buckets in this range.`}
        minSpan={query.minSpan}
        floor={query.floor}
        ceiling={query.ceiling}
      />
      {invalid > 0 && <p className="statistics-chart-note" role="note">
        {invalid} invalid {invalid === 1 ? 'bucket was' : 'buckets were'} omitted.
      </p>}
    </article>
  )
}

export function ReachabilityStrip({
  loaded,
  requestedRange,
  loading,
  target = '1.1.1.1',
}: {
  loaded?: LoadedSeries
  requestedRange: RangeID
  loading: boolean
  target?: string
}) {
  const points = usablePoints(loaded, [0, 1])
  const coverage = seriesCoverage(loaded, points.length)
  const reachable = points.filter((point) => reachabilityState(point) === 'up').length
  const mixed = points.filter((point) => reachabilityState(point) === 'mixed').length
  const unreachable = points.filter((point) => reachabilityState(point) === 'down').length
  const missing = coverage?.missing ?? 0
  const runs = reachabilityRuns(points, loaded)
  const latest = points.at(-1)
  const label = points.length > 0
    ? `ICMP reachability: ${bucketCount(reachable, 'all-reply')}, ${bucketCount(mixed, 'mixed-reply')}, ${bucketCount(unreachable, 'no-reply')}, and ${bucketCount(missing, 'missing')}.`
    : 'ICMP reachability: no stored buckets in this range.'

  return (
    <article className="statistics-chart statistics-reachability">
      <header className="statistics-chart-head">
        <div className="statistics-chart-title"><h3>ICMP reachability</h3></div>
        <LatestReading text={latest ? reachabilityWord(reachabilityState(latest)) : null}
          endsAt={latest ? latest.ts + resolutionSeconds(loaded?.data?.resolution) : null} resolution={loaded?.data?.resolution} />
      </header>
      <ChartMeta coverage={coverage} loaded={loaded} requestedRange={requestedRange} loading={loading} label="ICMP reachability">
        <p>Whether {target} replied to the gateway&apos;s ICMP probes in each stored bucket. A reply shows the path worked at that moment; it is not a claim about ISP or gateway uptime.</p>
        <p>Mixed means some probes in the bucket were answered and some were not.</p>
      </ChartMeta>
      {loaded?.error && <StateLine tone="warning">
        Refresh failed: {loaded.error}.{loaded.data && ` Last successful response retained${loaded.range && loaded.range !== requestedRange ? ` (${rangeName(loaded.range)})` : ''}.`}
      </StateLine>}
      <div className="statistics-reachability-figure" role="img" aria-label={label}>
        {loaded?.window && points.length > 0 ? (
          <svg viewBox="0 0 800 12" preserveAspectRatio="none" aria-hidden="true" focusable="false">
            <rect className="statistics-reachability-missing" x="0" y="0" width="800" height="12" />
            {runs.map((run) => (
              <rect
                key={`${run.start}:${run.state}`}
                className={`statistics-reachability-${run.state}`}
                x={run.x}
                y="0"
                width={run.width}
                height="12"
              />
            ))}
          </svg>
        ) : <span>No stored reachability buckets in this range.</span>}
      </div>
      <div className="statistics-reachability-legend" aria-hidden="true">
        <span data-state="up">All replied · {reachable}</span>
        <span data-state="mixed">Mixed replies · {mixed}</span>
        <span data-state="down">No replies · {unreachable}</span>
        <span data-state="missing">Missing · {missing}</span>
      </div>
    </article>
  )
}

function coverageWord(coverage: ReturnType<typeof seriesCoverage>): string {
  if (!coverage) return 'Awaiting data'
  return coverage.state === 'complete' ? 'Full history' : coverage.state === 'partial' ? 'History gaps' : 'No history'
}

function coverageSentence(coverage: ReturnType<typeof seriesCoverage>): string {
  if (!coverage) return 'No stored history has loaded for this range yet.'
  const head = `${decimal(coverage.observed)} of ${decimal(coverage.expected)} completed intervals have stored samples in this range.`
  return coverage.missing > 0
    ? `${head} ${decimal(coverage.missing)} ${coverage.missing === 1 ? 'interval is' : 'intervals are'} unobserved; blank space does not mean zero activity or downtime.`
    : `${head} Every completed interval in this range has a stored sample.`
}

function usablePoints(loaded: LoadedSeries | undefined, bounds?: readonly [number, number]): Point[] {
  if (!loaded?.data || !loaded.window) return []
  const [from, to] = loaded.window
  const seconds = resolutionSeconds(loaded.data.resolution)
  const unique = new Map<number, Point>()
  for (const point of loaded.data.points) {
    const values = [point.avg, point.min, point.max]
    if (!Number.isSafeInteger(point.ts) || point.ts % seconds !== 0 || point.ts < from || point.ts + seconds > to ||
      !Number.isSafeInteger(point.cnt) || point.cnt <= 0 ||
      values.some((value) => !Number.isFinite(value)) || point.min > point.avg || point.avg > point.max ||
      (bounds && values.some((value) => value < bounds[0] || value > bounds[1]))) continue
    unique.set(point.ts, point)
  }
  return [...unique.values()].sort((a, b) => a.ts - b.ts)
}

function seriesCoverage(loaded: LoadedSeries | undefined, observed: number) {
  if (!loaded?.data || !loaded.window) return null
  const seconds = resolutionSeconds(loaded.data.resolution)
  const first = Math.ceil(loaded.window[0] / seconds) * seconds
  const end = Math.floor(loaded.window[1] / seconds) * seconds
  const expected = Math.max(0, Math.floor((end - first) / seconds))
  const missing = Math.max(0, expected - observed)
  return {
    observed,
    expected,
    missing,
    state: observed === 0 ? 'unavailable' : missing === 0 ? 'complete' : 'partial',
  } as const
}

function reachabilityRuns(points: Point[], loaded?: LoadedSeries) {
  if (!loaded?.window || !loaded.data) return []
  const [from, to] = loaded.window
  const span = Math.max(1, to - from)
  const bucket = resolutionSeconds(loaded.data.resolution)
  const runs: { start: number; end: number; state: ReturnType<typeof reachabilityState>; x: number; width: number }[] = []
  for (const point of points) {
    const state = reachabilityState(point)
    const previous = runs.at(-1)
    if (previous && previous.state === state && point.ts - previous.end <= bucket * 1.5) {
      previous.end = point.ts
      previous.width = Math.max(1, ((Math.min(to, point.ts + bucket) - previous.start) / span) * 800)
      continue
    }
    runs.push({
      start: point.ts,
      end: point.ts,
      state,
      x: ((point.ts - from) / span) * 800,
      width: Math.max(1, (bucket / span) * 800),
    })
  }
  return runs
}

function reachabilityState(point: Point): 'up' | 'mixed' | 'down' {
  if (point.min >= 0.5) return 'up'
  if (point.max < 0.5) return 'down'
  return 'mixed'
}

function reachabilityWord(state: ReturnType<typeof reachabilityState>): string {
  return state === 'up' ? 'All replied' : state === 'mixed' ? 'Mixed replies' : 'No replies'
}

function uniqueKeys(...groups: (string[] | undefined)[]): string[] {
  return [...new Set(groups.flatMap((group) => group ?? []).filter((key) => key.trim() !== ''))].sort()
}

function resolutionSeconds(resolution?: Series['resolution']) {
  return resolution === '1h' ? 60 * 60 : 5 * 60
}

function rangeName(id: RangeID) {
  return ranges.find((option) => option.id === id)?.label ?? id
}

function bucketCount(count: number, label: string) {
  return `${decimal(count)} ${label} bucket${count === 1 ? '' : 's'}`
}

function errorText(reason: unknown) {
  return reason instanceof Error ? reason.message : String(reason)
}
