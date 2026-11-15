import { ageOrNever, ageTitle, NBSP, UNKNOWN } from '../lib/format'
import './Quantity.css'

/**
 * A formatted quantity with its unit set lighter than its value (design
 * direction 4.9): the value in --text-primary, the unit in --text-secondary,
 * same size, one no-break space between them. `text` is the output of a
 * `lib/format` function ("49.9 Mbps", "−57 dBm", "16.5 GB"); the unit is
 * whatever follows the last no-break space. Text without a unit (a bare number,
 * "23%", "—") renders as a value only, unless `percent` asks for a closing
 * percent sign to be set as the unit, with no space before it.
 */
export function Quantity({ text, percent, className }: {
  text: string
  /** Set the sign of "23%" as its unit, where the figure stands beside others that have one. */
  percent?: boolean
  className?: string
}) {
  const space = text.lastIndexOf(NBSP)
  const sign = space < 0 && percent === true && text.length > 1 && text.endsWith('%')
  const classes = className ? `quantity ${className}` : 'quantity'
  if (space < 0 && !sign) return <span className={classes}>{text}</span>
  const split = sign ? text.length - 1 : space
  return (
    <span className={classes}>
      <span className="quantity-value">{text.slice(0, split)}</span>
      {sign ? null : NBSP}
      <span className="quantity-unit">{text.slice(sign ? split : split + 1)}</span>
    </span>
  )
}

/**
 * How long ago something happened, as a <time> whose tooltip is the exact
 * time. `seconds` is an epoch-seconds timestamp (the controller API's unit);
 * `ms` is for the fields that carry milliseconds. A missing or zero timestamp
 * reads "never", not "now"; set `unknown` to read "—" for a value that is not
 * known rather than one that did not happen.
 */
export function Age({
  seconds,
  ms,
  now,
  unknown,
  prefix = '',
  suffix = '',
  className,
}: {
  seconds?: number | null
  ms?: number | null
  now?: number
  unknown?: boolean
  /** Words that belong to the same phrase ("Updated "), kept inside the element so the phrase is one text node. */
  prefix?: string
  suffix?: string
  className?: string
}) {
  const ts = ms != null ? Math.floor(ms / 1000) : seconds
  const known = typeof ts === 'number' && Number.isFinite(ts) && ts > 0
  if (!known) {
    return <span className={className}>{prefix}{unknown ? UNKNOWN : 'never'}{suffix}</span>
  }
  return (
    <time className={className} dateTime={new Date(ts * 1000).toISOString()} title={ageTitle(ts, now)}>
      {prefix}{ageOrNever(ts, now)}{suffix}
    </time>
  )
}
