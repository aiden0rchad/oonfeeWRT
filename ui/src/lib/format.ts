/**
 * The one module that formats numbers, units, ages, durations and dates
 * (design direction 4.9). Every function is pure; anything that depends on the
 * clock takes an optional `now` (epoch milliseconds) so tests can pin it.
 *
 * Conventions, all of them here and nowhere else:
 *  - one Intl locale for the whole UI: full stop for decimals, comma for thousands;
 *  - the minus sign is U+2212, never a hyphen;
 *  - a no-break space (U+00A0) sits between a value and its unit;
 *  - an unknown value is "—", never 0 and never blank;
 *  - timestamps are epoch SECONDS, the unit the controller API uses.
 */

const LOCALE = 'en-GB'
export const NBSP = '\u00a0'
export const MINUS = '\u2212'
export const UNKNOWN = '—'

type Maybe = number | null | undefined

const numberFormats = new Map<string, Intl.NumberFormat>()

function numberFormat(key: string, options: Intl.NumberFormatOptions): Intl.NumberFormat {
  let format = numberFormats.get(key)
  if (!format) {
    // 'negative' (ES2023) drops the sign of -0 and of values that round to zero; the bundled lib typings predate it.
    format = new Intl.NumberFormat(LOCALE, { signDisplay: 'negative', ...options } as Intl.NumberFormatOptions)
    numberFormats.set(key, format)
  }
  return format
}

function withMinus(text: string): string {
  return text.replace('-', MINUS)
}

function isNumber(value: Maybe): value is number {
  return typeof value === 'number' && Number.isFinite(value)
}

/** A grouped number with a fixed number of decimals. */
export function decimal(value: Maybe, decimals = 0): string {
  if (!isNumber(value)) return UNKNOWN
  return withMinus(numberFormat(`d${decimals}`, {
    minimumFractionDigits: decimals,
    maximumFractionDigits: decimals,
  }).format(value))
}

/** A grouped number with at most `digits` significant figures, no trailing zeros. */
function significant(value: number, digits: number): string {
  return withMinus(numberFormat(`s${digits}`, { maximumSignificantDigits: digits }).format(value))
}

/** Value and unit symbol joined by a no-break space: "54 °C", "−57 dBm". */
export function withUnit(value: Maybe, unit: string, decimals = 0): string {
  if (!isNumber(value)) return UNKNOWN
  return `${decimal(value, decimals)}${NBSP}${unit}`
}

/** A radio band code as its frequency: "2g" → "2.4 GHz". Null for anything else, so each caller words its own unknown. */
export function bandName(band: string | null | undefined): string | null {
  switch (band) {
    case '2g': return `2.4${NBSP}GHz`
    case '5g': return `5${NBSP}GHz`
    case '6g': return `6${NBSP}GHz`
    default: return null
  }
}

/** A grouped number with up to `maxDecimals` decimals and no trailing zeros: a configured value or a score, not a measurement. */
export function plainNumber(value: Maybe, maxDecimals = 2): string {
  if (!isNumber(value)) return UNKNOWN
  return withMinus(numberFormat(`p${maxDecimals}`, {
    minimumFractionDigits: 0,
    maximumFractionDigits: maxDecimals,
  }).format(value))
}

/** `plainNumber` with its unit: "80 ms", "2.5 s", "5%". A percent sign takes no space. */
export function measure(value: Maybe, unit: string, maxDecimals = 2): string {
  if (!isNumber(value)) return UNKNOWN
  return unit === '%' ? `${plainNumber(value, maxDecimals)}%` : `${plainNumber(value, maxDecimals)}${NBSP}${unit}`
}

/** "23%", "0.3%". No space before the sign; exactly zero prints "0%". */
export function percent(value: Maybe, decimals = 0): string {
  if (!isNumber(value)) return UNKNOWN
  if (value === 0) return '0%'
  return `${decimal(value, decimals)}%`
}

/**
 * A percentage on a chart axis. `step` is the spacing between neighbouring
 * ticks: precision comes from the spacing, so ticks 0.2 apart around 63 get
 * "62.8%", "63.0%", "63.2%" rather than three copies of "63%". Without a step
 * (a tooltip, a table cell) one decimal is used below 10 and none above.
 */
export function axisPercent(value: number, step?: number): string {
  const decimals = step === undefined || step <= 0
    ? (Math.abs(value) < 10 ? 1 : 0)
    : Math.min(3, Math.max(0, Math.ceil(-Math.log10(step))))
  return percent(value, decimals)
}

const rateUnits = ['bps', 'kbps', 'Mbps', 'Gbps']
const volumeUnits = ['B', 'kB', 'MB', 'GB', 'TB']

/** Scale by 1000 until the value fits three significant figures, rolling over at 999.5. */
function scaled(value: number, units: string[]): string {
  const sign = value < 0 ? -1 : 1
  let magnitude = Math.abs(value)
  let index = 0
  while (index < units.length - 1 && Number(magnitude.toPrecision(3)) >= 1000) {
    magnitude /= 1000
    index += 1
  }
  return `${significant(sign * magnitude, 3)}${NBSP}${units[index]}`
}

/**
 * A data rate, always in bits per second with at most three significant
 * figures. The input is bits per second, or bytes per second when `unit` is
 * 'B/s' (×8): "850 kbps", "49.9 Mbps", "1.2 Gbps".
 */
export function rate(value: Maybe, unit?: string): string {
  if (!isNumber(value)) return UNKNOWN
  return scaled(unit === 'B/s' ? value * 8 : value, rateUnits)
}

/** A rate whose input is bytes per second: a stable function for chart axes. */
export function rateFromBytes(value: number): string {
  return rate(value, 'B/s')
}

/** A negotiated link speed, given in Mb/s, in the same units as every other rate: "100 Mbps", "2.5 Gbps". */
export function linkSpeed(mbps: Maybe): string {
  if (!isNumber(mbps)) return UNKNOWN
  return rate(mbps * 1e6)
}

/** The same speed short enough to print under a port on the front panel: "10M", "100M", "1G", "2.5G". */
export function linkSpeedShort(mbps: Maybe): string {
  if (!isNumber(mbps)) return UNKNOWN
  return mbps >= 1000 ? `${significant(mbps / 1000, 3)}G` : `${significant(mbps, 3)}M`
}

/** A byte count in decimal units with three significant figures: "16.5 GB". */
export function volume(bytes: Maybe): string {
  if (!isNumber(bytes)) return UNKNOWN
  return scaled(bytes, volumeUnits)
}

/** Latency in milliseconds: one decimal below 100 ms, an integer from 100 ms. */
export function latency(ms: Maybe): string {
  if (!isNumber(ms)) return UNKNOWN
  const wide = Math.abs(Number(ms.toFixed(1))) >= 100
  return `${decimal(ms, wide ? 0 : 1)}${NBSP}ms`
}

/** Load average: two decimals, no unit. */
export function loadAverage(value: Maybe): string {
  return decimal(value, 2)
}

/** A temperature in whole degrees Celsius: "54 °C", "−5 °C". The kernel reports millidegrees; a degree is the resolution worth reading. */
export function temperature(celsius: Maybe): string {
  if (!isNumber(celsius)) return UNKNOWN
  return `${decimal(celsius, 0)}${NBSP}°C`
}

/**
 * An average that may be fractional, such as a 5-minute mean of a station
 * count: an integer as an integer, anything else with one decimal ("4.5"), and
 * a positive value too small for one decimal as "< 0.1". Exactly zero prints
 * "0"; a positive value is never printed as zero. The space is an ordinary
 * one, so `Quantity` does not read the "0.1" as a unit.
 */
export function average(value: Maybe): string {
  if (!isNumber(value)) return UNKNOWN
  if (Number.isInteger(value)) return decimal(value)
  if (value > 0 && value < 0.05) return '< 0.1'
  return decimal(value, 1)
}

/** Signal strength in dBm, as a stable function for chart axes. */
export function dbm(value: number): string {
  return withUnit(value, 'dBm')
}

/** "≥ 6": a lower bound. In a sentence, write "at least 6". */
export function lowerBound(value: Maybe): string {
  if (!isNumber(value)) return UNKNOWN
  return `≥${NBSP}${decimal(value, 0)}`
}

/** "1–100 of 1,240": an en-dash range with no spaces, and an optional total. */
export function range(from: number, to: number, total?: number): string {
  const span = `${decimal(from)}–${decimal(to)}`
  return total === undefined ? span : `${span} of ${decimal(total)}`
}

function nowSeconds(now: number): number {
  return Math.floor(now / 1000)
}

/**
 * How long ago a timestamp (epoch seconds) was: "now" under 10 s, then
 * "45 s ago", "2 min ago", "3 h ago", "2 d ago". A time in the future is "now".
 */
export function age(ts: Maybe, now: number = Date.now()): string {
  if (!isNumber(ts)) return UNKNOWN
  const seconds = Math.max(0, nowSeconds(now) - ts)
  if (seconds < 10) return 'now'
  if (seconds < 60) return `${Math.floor(seconds)} s ago`
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min ago`
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} h ago`
  return `${Math.floor(seconds / 86400)} d ago`
}

/**
 * Age of something that may never have happened. A missing or zero timestamp
 * is "never", not "now": a device nobody has seen is not a device seen just now.
 */
export function ageOrNever(ts: Maybe, now: number = Date.now()): string {
  return isNumber(ts) && ts > 0 ? age(ts, now) : 'never'
}

/** The exact time for the tooltip of an age: "14 Nov, 16:20:05". */
export function ageTitle(ts: Maybe, now: number = Date.now()): string {
  return dateTime(ts, { seconds: true, now })
}

/** A span in seconds as its two largest units: "12 d 4 h", "3 h 20 min", "5 min", "45 s". */
export function duration(totalSeconds: Maybe): string {
  if (!isNumber(totalSeconds)) return UNKNOWN
  const total = Math.max(0, Math.floor(totalSeconds))
  const days = Math.floor(total / 86400)
  const hours = Math.floor((total % 86400) / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  const seconds = total % 60
  if (days > 0) return hours > 0 ? `${days} d ${hours} h` : `${days} d`
  if (hours > 0) return minutes > 0 ? `${hours} h ${minutes} min` : `${hours} h`
  if (minutes > 0) return `${minutes} min`
  return `${seconds} s`
}

const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']

function twoDigits(value: number): string {
  return String(value).padStart(2, '0')
}

/**
 * "14 Nov, 16:20" on a 24-hour clock, in the viewer's time zone. The year is
 * added only when it is not the current one ("14 Nov 2025, 16:20"); seconds
 * only on request (the Logs screen).
 */
export function dateTime(
  ts: Maybe,
  options: { seconds?: boolean; now?: number } = {},
): string {
  if (!isNumber(ts)) return UNKNOWN
  const date = new Date(ts * 1000)
  const current = new Date(options.now ?? Date.now())
  const year = date.getFullYear() === current.getFullYear() ? '' : ` ${date.getFullYear()}`
  const clock = `${twoDigits(date.getHours())}:${twoDigits(date.getMinutes())}`
  const time = options.seconds ? `${clock}:${twoDigits(date.getSeconds())}` : clock
  return `${date.getDate()} ${months[date.getMonth()]}${year}, ${time}`
}

/** The clock part of `dateTime` with seconds: "18:05:00". For a row under a date header (Logs). */
export function clockTime(ts: Maybe): string {
  if (!isNumber(ts)) return UNKNOWN
  const date = new Date(ts * 1000)
  return `${twoDigits(date.getHours())}:${twoDigits(date.getMinutes())}:${twoDigits(date.getSeconds())}`
}

/** The day part of `dateTime`: "14 Nov", with the year only when it is not the current one. */
export function calendarDay(ts: Maybe, now: number = Date.now()): string {
  if (!isNumber(ts)) return UNKNOWN
  const date = new Date(ts * 1000)
  const year = date.getFullYear() === new Date(now).getFullYear() ? '' : ` ${date.getFullYear()}`
  return `${date.getDate()} ${months[date.getMonth()]}${year}`
}

/** `dateTime` for a timestamp in epoch milliseconds, the unit some API fields use. */
export function dateTimeMs(
  ms: Maybe,
  options: { seconds?: boolean; now?: number } = {},
): string {
  return isNumber(ms) ? dateTime(ms / 1000, options) : UNKNOWN
}

/**
 * The time of day of a timestamp (epoch seconds) for a sentence: "14:05" when
 * it falls on today's date, otherwise the full `dateTime` ("14 Nov, 23:50"), so
 * a time from before midnight is never read as today's.
 */
export function timeOfDay(ts: Maybe, now: number = Date.now()): string {
  if (!isNumber(ts)) return UNKNOWN
  const date = new Date(ts * 1000)
  if (date.toDateString() !== new Date(now).toDateString()) return dateTime(ts, { now })
  return `${twoDigits(date.getHours())}:${twoDigits(date.getMinutes())}`
}

/**
 * Labels for the ticks (epoch seconds) of a time axis, on the same 24-hour
 * clock and day format as `dateTime`. Ticks that all fall on midnight (a
 * multi-day window) read "15 Nov". Otherwise each reads "16:20", and the first
 * tick and every tick on a new day carry the day on a second line, so a
 * window that crosses midnight says which side is which.
 */
export function axisTimes(ticks: number[], now: number = Date.now()): string[] {
  return thinAxisTimes(ticks, () => true, now)
}

/**
 * `axisTimes` with ticks left unlabelled (''): `fits` is asked of each tick in
 * order with the label it would carry, and a tick it refuses gets none. The
 * day line goes on the first labelled tick and on every labelled tick of a new
 * day, so a skipped tick never takes the day (or the year) with it.
 */
export function thinAxisTimes(ticks: number[], fits: (tick: number, label: string) => boolean, now: number = Date.now()): string[] {
  const current = new Date(now).getFullYear()
  const dates = ticks.map((ts) => new Date(ts * 1000))
  const day = (date: Date) =>
    `${date.getDate()} ${months[date.getMonth()]}${date.getFullYear() === current ? '' : ` ${date.getFullYear()}`}`
  const daysOnly = dates.length > 1 && dates.every((date) => date.getHours() === 0 && date.getMinutes() === 0)
  let previous: Date | null = null
  return dates.map((date, index) => {
    const clock = `${twoDigits(date.getHours())}:${twoDigits(date.getMinutes())}`
    const label = daysOnly ? day(date)
      : !previous || previous.toDateString() !== date.toDateString() ? `${clock}\n${day(date)}` : clock
    if (!fits(ticks[index], label)) return ''
    previous = date
    return label
  })
}

/** An ISO 8601 date-time string as a `dateTime`; an unparseable or empty value is "—". */
export function dateTimeIso(
  value: string | null | undefined,
  options: { seconds?: boolean; now?: number } = {},
): string {
  if (!value) return UNKNOWN
  return dateTimeMs(new Date(value).getTime(), options)
}

/** A MAC address in lower case with colons: "02:00:5e:10:00:20". */
export function mac(value: string | null | undefined): string {
  if (!value) return UNKNOWN
  return value.trim().toLowerCase().replace(/-/g, ':')
}
