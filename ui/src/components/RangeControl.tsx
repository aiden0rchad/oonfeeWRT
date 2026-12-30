import { useUrlFilters } from './gridHooks'
import './RangeControl.css'

export interface RangeOption<Id extends string = string> {
  id: Id
  /** Shown on the button: "6 h", "7 d". */
  short: string
  /** The button's accessible name, which starts with the short label: "6 hours". */
  label: string
}

/**
 * The one time-range control of Insights: a segmented row of pressed buttons
 * inside one 1 px boundary, the selected segment in the accent's quiet fill.
 * Statistics and Reports pass their own options; the look and the keyboard are
 * the same on both.
 */
export function RangeControl<Id extends string>({ label, options, value, onChange }: {
  /** Accessible name of the group. */
  label: string
  options: readonly RangeOption<Id>[]
  value: Id
  onChange: (id: Id) => void
}) {
  return (
    <div className="range-control" role="group" aria-label={label}>
      {options.map((option) => (
        <button key={option.id} type="button" aria-pressed={value === option.id} aria-label={option.label}
          onClick={() => { if (value !== option.id) onChange(option.id) }}>
          {option.short}
        </button>
      ))}
    </div>
  )
}

/**
 * The selected range, kept in the URL as `?range=` so a link or a reload opens
 * the same range. An unknown value reads as the default and is never written
 * back as if it had been chosen.
 */
export function useRangeParam<Id extends string>(options: readonly RangeOption<Id>[], fallback: Id): [Id, (id: Id) => void] {
  const [{ range }, setQuery] = useUrlFilters({ range: fallback as string })
  const known = options.find((option) => option.id === range)
  return [known ? known.id : fallback, (id: Id) => setQuery({ range: id })]
}
