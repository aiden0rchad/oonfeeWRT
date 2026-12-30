import { useId } from 'react'
import type { SpeedTestJob } from '../lib/api'
import { sourceLabel, sourceOf } from '../lib/speedtest'
import type { SpeedSource } from '../lib/speedtest'
import './SpeedSourcePicker.css'

/**
 * Which provider and server a speed-test chart shows (Phase 23). Results of
 * two sources are never one series, so a chart shows one source and this
 * picks it. A native radio group drawn as segments: Tab enters at the chosen
 * source, the arrow keys move and chart the next one, the next Tab leaves.
 * The legend, each source's count of completed tests and the checked dot are
 * printed, so the choice is never shown by colour alone. The options stack at
 * full width when the space they sit in (a card or a section) is narrow.
 */
export function SpeedSourcePicker({ sources, completed, value, onChange }: {
  sources: SpeedSource[]
  /** The completed tests the counts are of. */
  completed: SpeedTestJob[]
  value: string
  onChange: (key: string) => void
}) {
  const name = useId()
  return (
    <div className="speed-source-picker">
      <fieldset>
        <legend>Charted source</legend>
        <div className="speed-source-picker-options">
          {sources.map((source) => {
            const count = completed.filter((job) => sourceOf(job).key === source.key).length
            return (
              <label key={source.key}>
                <input type="radio" name={name} value={source.key} checked={value === source.key}
                  onChange={() => onChange(source.key)} />
                <span>{sourceLabel(source)} · {count} completed {count === 1 ? 'test' : 'tests'}</span>
              </label>
            )
          })}
        </div>
      </fieldset>
    </div>
  )
}
