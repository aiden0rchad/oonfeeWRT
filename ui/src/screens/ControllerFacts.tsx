import { useEffect, useState } from 'react'
import { api } from '../lib/api'
import { Button } from '../components/ui'
import { Group, Row } from '../components/SettingsParts'
import { decimal } from '../lib/format'

/**
 * What the controller is polling, as two diagnostic facts (they were Dashboard tiles). Read when Diagnostics opens and
 * again only when Retry is pressed; nothing is polled and nothing is written.
 */
export function ControllerFacts() {
  const [facts, setFacts] = useState<{ focused: number; series: number } | null>(null)
  const [failure, setFailure] = useState('')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    setFacts(null); setFailure('')
    void (async () => {
      try {
        const dashboard = await api.dashboard(controller.signal)
        if (controller.signal.aborted) return
        setFacts({ focused: dashboard.focused_devices, series: dashboard.series_count })
      } catch (cause) {
        if (!controller.signal.aborted) setFailure(cause instanceof Error ? cause.message : String(cause))
      }
    })()
    return () => controller.abort()
  }, [attempt])
  const value = (n: number | undefined) => facts && n !== undefined ? decimal(n) : <span className="settings-muted">{failure ? 'Unavailable' : 'Reading…'}</span>
  return (
    <Group title="Polling" anchor="diagnostics-polling"
      description="What the controller is collecting now. Read when this section opens."
      actions={failure || attempt > 0 ? <Button aria-disabled={!facts && !failure ? true : undefined} onClick={() => { if (facts || failure) setAttempt((n) => n + 1) }}>{failure || !facts ? 'Retry' : 'Read again'}</Button> : undefined}>
      {failure && <p role="alert" className="integration-error">Could not read polling facts: {failure}</p>}
      <Row label="Devices in poll focus" help="Devices polled at the faster focus rate right now; 0 is normal.">{value(facts?.focused)}</Row>
      <Row label="Series stored" help="Time series the controller currently keeps.">{value(facts?.series)}</Row>
    </Group>
  )
}
