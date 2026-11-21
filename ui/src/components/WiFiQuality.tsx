import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import type { WiFiQuality } from '../lib/api'
import { apCoverage, coverageText, qualityScore, radioComponents, radioLabel, radioLeftOutText, radioUnknownWhy } from '../lib/wifiQuality'
import { Age, Quantity } from './Quantity'
import { Unknown } from './ui'
import './WiFiQuality.css'

/** The panel asks again this often: a reading changes once per five-minute bucket. */
const PANEL_REFRESH_MS = 60_000

/** A first load quicker than this shows nothing, so the section does not flash a placeholder (design direction 4.10). */
const PANEL_LOADING_DELAY_MS = 150

/** After this long a first load adds "Still loading…" (design direction 4.10). */
const PANEL_STILL_LOADING_MS = 10_000

/** The dash where the reason is printed beside it, so a tooltip would only repeat it: text, not a control. */
function PlainDash({ label }: { label: string }) {
  return <span role="img" aria-label={label}>—</span>
}

/** How the reading is made: the three weights on their own lines, then the rules that leave it empty. */
export function WiFiQualityMethod() {
  return (
    <div className="wifi-quality-method-body">
      <p>Each radio is scored out of 100 from three measurements:</p>
      <ul>
        <li><b>Half:</b> the average wifi-v1 score of the clients on the radio</li>
        <li><b>A quarter:</b> airtime headroom, 100 minus utilisation</li>
        <li><b>A quarter:</b> retry headroom, 100 minus the retry rate</li>
      </ul>
      <p>
        Every radio that had clients needs all three; if one is missing the reading stays empty and is never worked
        out from the rest. The access point shows its lowest radio. A radio that was off or had no clients is left
        out, but only when every client of the access point can be placed on one radio.
      </p>
      <p>
        A client counts towards a radio only if it stayed on that one radio for the whole five minutes, every check in
        that window counted the radio's clients, and the radio list read before and after it agrees on which radio
        each network belongs to.
      </p>
      <p>These are measured only while someone has the access point's device panel open.</p>
    </div>
  )
}

/** Each radio with its score, dash or state, and the three components it rests on, always all three. */
export function WiFiQualityRadios({ quality }: { quality: WiFiQuality }) {
  if (quality.radios.length === 0) {
    return <p className="wifi-quality-note">No radio of this access point recorded anything in the last 6 hours.</p>
  }
  return (
    <ul className="wifi-quality-radios">
      {quality.radios.map((radio) => {
        const leftOut = radioLeftOutText(radio)
        return (
          <li key={radio.radio_key}>
            <div className="wifi-quality-radio-head">
              <span className="wifi-quality-radio-name">{radioLabel(radio)}</span>
              <span className="wifi-quality-radio-score">
                {radio.score != null ? <Quantity text={qualityScore(radio.score)} />
                  : leftOut ?? (radio.state === 'unavailable' && radio.reason
                    // The paragraph under the radio gives the reason; the dash only says there is no score.
                    ? <PlainDash label="Unknown score" />
                    : <Unknown why={radioUnknownWhy(radio)} />)}
              </span>
            </div>
            {radio.state !== 'off' && (
              <dl className="wifi-quality-components">
                {radioComponents(radio).map(({ label, value }) => (
                  <div key={label}><dt>{label}</dt><dd>{value ?? 'not recorded'}</dd></div>
                ))}
                <div><dt>Clients</dt><dd>{coverageText(radio.clients_covered, radio.clients_associated)}</dd></div>
              </dl>
            )}
            {radio.state === 'unavailable' && radio.reason && <p className="wifi-quality-note">{radio.reason}</p>}
          </li>
        )
      })}
    </ul>
  )
}

/**
 * The access point's score out of 100, or the dash and why there is none, with the window and coverage. The reason is
 * printed right under a null score, so the dash itself is plain text there, not a second copy of it in a tooltip.
 */
export function WiFiQualitySummary({ quality, now }: { quality: WiFiQuality; now?: number }) {
  const reasonShown = quality.score == null && !!quality.reason
  return (
    <>
      <p className="wifi-quality-score">
        {quality.score != null
          ? <Quantity className="wifi-quality-figure" text={qualityScore(quality.score)} />
          : reasonShown
            ? <span className="wifi-quality-figure"><PlainDash label="Unknown" /></span>
            : <span className="wifi-quality-figure"><Unknown why="no reading" /></span>}
        <span className="wifi-quality-of"> out of 100{quality.score != null ? ', its lowest radio' : ''}</span>
        {quality.freshness === 'last_observed' && quality.as_of != null && (
          <span className="wifi-quality-observed"><Age ms={quality.as_of} now={now} prefix="Last observed " /></span>
        )}
      </p>
      {reasonShown && <p className="wifi-quality-reason">{quality.reason}</p>}
      {quality.as_of != null && (
        <p className="wifi-quality-note">
          {apCoverage(quality)} · <Age ms={quality.as_of} now={now} prefix="five-minute window ending " />
        </p>
      )}
    </>
  )
}

/** The device panel's reading for one access point: the score, its window and coverage, then each radio. */
export function WiFiQualityPanel({ deviceID }: { deviceID: number }) {
  const [quality, setQuality] = useState<WiFiQuality | null>(null)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState<'hidden' | 'shown' | 'slow'>('hidden')
  const [busy, setBusy] = useState(false)
  const controller = useRef<AbortController | null>(null)
  const panel = useRef<HTMLDivElement>(null)
  // A read that succeeds removes the failure and its Retry button. If the keyboard focus was there (a Retry the user
  // pressed, or one they had reached when the scheduled refresh recovered first), it moves to the reading.
  const refocus = useRef(false)
  const failure = useRef<HTMLDivElement>(null)
  const read = useCallback(() => {
    controller.current?.abort()
    const current = new AbortController()
    controller.current = current
    const { signal } = current
    setBusy(true)
    api.wifiQuality(deviceID, signal)
      .then((response) => {
        if (signal.aborted) return
        setQuality(response.access_points.find((point) => point.device_id === deviceID) ?? null)
        if (failure.current?.contains(document.activeElement)) refocus.current = true
        setError('')
      })
      .catch((reason: unknown) => {
        if (signal.aborted) return
        refocus.current = false
        setError(reason instanceof Error ? reason.message : String(reason))
      })
      .finally(() => {
        if (!signal.aborted) setBusy(false)
      })
  }, [deviceID])
  useEffect(() => {
    setQuality(null)
    setError('')
    setLoading('hidden')
    const shown = window.setTimeout(() => setLoading('shown'), PANEL_LOADING_DELAY_MS)
    const slow = window.setTimeout(() => setLoading('slow'), PANEL_STILL_LOADING_MS)
    read()
    const timer = window.setInterval(read, PANEL_REFRESH_MS)
    return () => {
      window.clearTimeout(shown)
      window.clearTimeout(slow)
      window.clearInterval(timer)
      controller.current?.abort()
    }
  }, [read])
  useEffect(() => {
    if (!refocus.current || error || !quality) return
    refocus.current = false
    const active = document.activeElement
    if (!active || active === document.body) panel.current?.focus()
  }, [quality, error])

  // A text button, as the error state asks (design direction 4.10). While a
  // retry runs it stays focusable, says so and looks busy rather than pressable.
  const retry = (
    <button type="button" className="wifi-quality-retry" aria-disabled={busy} data-busy={busy || undefined} onClick={() => {
      if (busy) return
      refocus.current = true
      read()
    }}>{busy ? 'Retrying…' : 'Retry'}</button>
  )
  const failed = (what: string) => (
    <div className="wifi-quality-failure" role="alert" ref={failure}>
      <p className="wifi-quality-failed"><span className="wifi-quality-dot" aria-hidden="true" />{what}</p>
      <p className="wifi-quality-note wifi-quality-reason">{error}</p>
      {retry}
    </div>
  )
  if (error && !quality) return failed('The reading could not be loaded.')
  if (!quality) {
    if (loading === 'hidden') return null
    return (
      <div className="wifi-quality-loading">
        <span className="visually-hidden" role="status">
          {loading === 'slow' ? 'Still loading the Wi-Fi quality reading…' : 'Loading the Wi-Fi quality reading…'}
        </span>
        <div aria-hidden="true">
          <i className="wifi-quality-block" style={{ width: '30%' }} />
          <i className="wifi-quality-block" style={{ width: '70%' }} />
          <i className="wifi-quality-block" style={{ width: '55%' }} />
          <i className="wifi-quality-block" style={{ width: '55%' }} />
        </div>
        {loading === 'slow' && <p className="wifi-quality-note" aria-hidden="true">Still loading…</p>}
      </div>
    )
  }
  return (
    <div className="wifi-quality-panel" ref={panel} tabIndex={-1} aria-label="Wi-Fi quality reading">
      <WiFiQualitySummary quality={quality} />
      {error && failed('The reading could not be refreshed. The one shown was loaded before.')}
      {quality.radios.length > 0 && <WiFiQualityRadios quality={quality} />}
      <details className="wifi-quality-method">
        <summary>How Wi-Fi quality is calculated</summary>
        <WiFiQualityMethod />
      </details>
    </div>
  )
}
