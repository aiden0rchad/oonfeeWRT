import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import type { Site } from '../lib/api'
import { notifyStaged } from '../lib/stagedChanges'
import { useApplyFlowOptional } from './ApplyFlow'
import { Banner, Toggle } from '../components/ui'
import { PanelSection } from '../components/PropertyPanel'

/**
 * Per-device overrides, in the device panel's Manage tab, where the device is
 * the subject (they were a device-by-option matrix in Settings).
 *
 * The list of what can be overridden is short on purpose, and the note says
 * why: SSID, passphrase, security mode and roaming are not on it. Keeping those
 * identical across every AP is what a controller is for, and a client roaming
 * between APs that disagree about them does not fail cleanly — it fails
 * intermittently, which is far worse to debug.
 *
 * Everything set here for the device is listed back, because the danger of
 * overrides is never a single one. It is a fleet that drifts apart device by
 * device until nobody can say what is actually deployed. Like every desired-state
 * edit, a change here writes the site model only; the apply bar then appears.
 */
export function DeviceOverrides({
  deviceID, managed, active,
}: {
  deviceID: number
  /** False for a monitor-only device: it is excluded from site editing, Preview and Apply. */
  managed: boolean
  /** The Manage tab is showing; the site model is read the first time it is. */
  active: boolean
}) {
  const [site, setSite] = useState<Site | null>(null)
  const [pending, setPending] = useState<Record<string, string>>({})
  const [loadError, setLoadError] = useState('')
  const [changeError, setChangeError] = useState('')
  const asked = useRef(false)
  // Who may write is the shell's to know; the apply flow carries it.
  const flow = useApplyFlowOptional()
  const reason = flow && !flow.canWrite ? flow.readOnlyReason : ''

  const load = useCallback(async () => {
    try {
      const next = await api.site()
      if (next && Array.isArray(next.wlans)) {
        setSite(next)
        setLoadError('')
      }
    } catch (error) {
      setLoadError(error instanceof Error ? error.message : String(error))
    }
  }, [])

  useEffect(() => {
    if (!active || asked.current) return
    asked.current = true
    void load()
  }, [active, load])

  // A different device is a different subject.
  useEffect(() => setPending({}), [deviceID])

  if (!managed) {
    return (
      <PanelSection title="Per-device overrides">
        <p className="panel-note">Monitor-only devices are excluded from site editing, so they have no overrides.</p>
      </PanelSection>
    )
  }
  if (!site) {
    return loadError
      ? <PanelSection title="Per-device overrides"><div role="alert"><Banner tone="critical">{loadError}</Banner></div></PanelSection>
      : null
  }
  if (site.wlans.length === 0) return null

  const forDevice = (site.overrides ?? []).filter((o) => o.device_id === deviceID)
  const pendingKey = (wlanID: number, key: string) => `${deviceID}.${wlanID}.${key}`
  const valueOf = (wlanID: number, key: string) => {
    const k = pendingKey(wlanID, key)
    return Object.prototype.hasOwnProperty.call(pending, k)
      ? pending[k]
      : forDevice.find((o) => o.wlan_id === wlanID && o.key === key)?.value ?? ''
  }

  async function set(wlanID: number, key: string, value: string) {
    const k = pendingKey(wlanID, key)
    setPending((current) => ({ ...current, [k]: value }))
    setChangeError('')
    try {
      await api.setOverride(deviceID, wlanID, key, value)
      notifyStaged()
      await load()
    } catch (error) {
      setChangeError(error instanceof Error ? error.message : String(error))
    } finally {
      setPending((current) => {
        const next = { ...current }
        delete next[k]
        return next
      })
    }
  }

  return (
    <PanelSection title="Per-device overrides">
      {changeError && <div role="alert"><Banner tone="critical">{changeError}</Banner></div>}
      {reason && <p className="panel-note" role="note">{reason}</p>}
      {forDevice.length > 0 && (
        <div className="panel-note">
          This device currently deviates from the site model:
          <ul style={{ margin: '4px 0 0', paddingLeft: 18 }}>
            {forDevice.map((o) => <li key={`${o.wlan_id}.${o.key}`}>{o.describe}</li>)}
          </ul>
        </div>
      )}
      {site.wlans.map((w) => (
        <div key={w.id} className="panel-override">
          <div className="panel-override-name">{w.ssid}</div>
          <div className="panel-override-toggles">
            {([['disabled', 'Do not publish here'], ['hidden', 'Hide here'], ['isolate', 'Isolate clients here']] as const).map(([key, label]) => (
              <Toggle
                key={key}
                label={label}
                on={valueOf(w.id, key) === '1'}
                disabled={!!reason || Object.prototype.hasOwnProperty.call(pending, pendingKey(w.id, key))}
                onChange={(v) => set(w.id, key, v ? '1' : '')}
              />
            ))}
          </div>
        </div>
      ))}
      {site.override_note && <p className="panel-note">{site.override_note}.</p>}
    </PanelSection>
  )
}
