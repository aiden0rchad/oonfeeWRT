import { describe, expect, it } from 'vitest'
import {
  age,
  average,
  ageOrNever,
  ageTitle,
  axisPercent,
  axisTimes,
  dateTime,
  dateTimeIso,
  dateTimeMs,
  dbm,
  decimal,
  duration,
  latency,
  loadAverage,
  lowerBound,
  mac,
  measure,
  percent,
  plainNumber,
  range,
  rate,
  timeOfDay,
  rateFromBytes,
  volume,
  withUnit,
} from './format'

const NB = '\u00a0'
const MINUS = '\u2212'

describe('numbers', () => {
  it('uses full stops for decimals, commas for thousands and U+2212 for negatives', () => {
    expect(decimal(1240)).toBe('1,240')
    expect(decimal(49.94, 1)).toBe('49.9')
    expect(decimal(-57)).toBe(`${MINUS}57`)
    expect(decimal(-1234.5, 1)).toBe(`${MINUS}1,234.5`)
  })

  it('never prints a negative zero', () => {
    expect(decimal(-0.04, 1)).toBe('0.0')
    expect(decimal(-0)).toBe('0')
  })

  it('prints a missing or non-finite value as an em dash, never 0 or blank', () => {
    for (const bad of [null, undefined, NaN, Infinity]) {
      expect(decimal(bad)).toBe('—')
      expect(percent(bad)).toBe('—')
      expect(rate(bad)).toBe('—')
      expect(volume(bad)).toBe('—')
      expect(latency(bad)).toBe('—')
      expect(withUnit(bad, 'ms')).toBe('—')
      expect(duration(bad)).toBe('—')
      expect(dateTime(bad)).toBe('—')
    }
    expect(mac(null)).toBe('—')
    expect(mac('')).toBe('—')
  })
})

describe('units with a symbol', () => {
  it('joins value and unit with a no-break space', () => {
    expect(withUnit(54, '°C')).toBe(`54${NB}°C`)
    expect(withUnit(13, 'ms')).toBe(`13${NB}ms`)
    expect(withUnit(5, 'GHz')).toBe(`5${NB}GHz`)
    expect(withUnit(80, 'MHz')).toBe(`80${NB}MHz`)
    expect(withUnit(0, 'ms')).toBe(`0${NB}ms`)
  })

  it('writes a negative dBm reading with the minus sign', () => {
    expect(withUnit(-57, 'dBm')).toBe(`${MINUS}57${NB}dBm`)
    expect(dbm(-57)).toBe(`${MINUS}57${NB}dBm`)
  })
})

describe('percent', () => {
  it('has no space before the sign', () => {
    expect(percent(23)).toBe('23%')
    expect(percent(23.4)).toBe('23%')
    expect(percent(0.3, 1)).toBe('0.3%')
    expect(percent(5, 1)).toBe('5.0%')
  })

  it('prints exactly zero as 0%, whatever the decimals', () => {
    expect(percent(0)).toBe('0%')
    expect(percent(0, 1)).toBe('0%')
  })

  it('uses the minus sign for negatives', () => {
    expect(percent(-2.5, 1)).toBe(`${MINUS}2.5%`)
  })
})

describe('axisPercent', () => {
  it('takes its precision from the tick spacing so neighbouring ticks differ', () => {
    const labels = [62.8, 63.0, 63.2].map((v) => axisPercent(v, 0.2))
    expect(new Set(labels).size).toBe(3)
    expect(labels[0]).toBe('62.8%')
  })

  it('drops decimals when the ticks are far apart', () => {
    expect(axisPercent(63.2, 20)).toBe('63%')
    expect(axisPercent(63.2, 5)).toBe('63%')
  })

  it('falls back to magnitude with no step', () => {
    expect(axisPercent(63.2)).toBe('63%')
    expect(axisPercent(6.32)).toBe('6.3%')
  })

  it('caps the decimals it will ask for', () => {
    expect(axisPercent(63.20000001, 0.0000001)).toBe('63.200%')
  })
})

describe('rate', () => {
  it('is always bits per second, with at most three significant figures', () => {
    expect(rate(850_000)).toBe(`850${NB}kbps`)
    expect(rate(49_900_000)).toBe(`49.9${NB}Mbps`)
    expect(rate(412_000_000)).toBe(`412${NB}Mbps`)
    expect(rate(1_200_000_000)).toBe(`1.2${NB}Gbps`)
    expect(rate(999)).toBe(`999${NB}bps`)
    expect(rate(0)).toBe(`0${NB}bps`)
    expect(rate(1_234_567)).toBe(`1.23${NB}Mbps`)
  })

  it('converts bytes per second to bits per second', () => {
    expect(rate(125, 'B/s')).toBe(`1${NB}kbps`)
    expect(rate(1_250_000, 'B/s')).toBe(`10${NB}Mbps`)
    expect(rate(250_000_000, 'B/s')).toBe(`2${NB}Gbps`)
    expect(rate(0, 'B/s')).toBe(`0${NB}bps`)
    expect(rateFromBytes(1_250_000)).toBe(`10${NB}Mbps`)
    expect(rate(999, 'bps')).toBe(`999${NB}bps`)
  })

  it('rolls over to the next unit when rounding reaches 1000', () => {
    expect(rate(999_000)).toBe(`999${NB}kbps`)
    expect(rate(999_400)).toBe(`999${NB}kbps`)
    expect(rate(999_500)).toBe(`1${NB}Mbps`)
    expect(rate(999_999_999)).toBe(`1${NB}Gbps`)
    expect(rate(999.6)).toBe(`1${NB}kbps`)
  })

  it('stays in Gbps for very large rates', () => {
    expect(rate(12_400_000_000_000)).toBe(`12,400${NB}Gbps`)
  })
})

describe('volume', () => {
  it('is decimal bytes with three significant figures', () => {
    expect(volume(16_500_000_000)).toBe(`16.5${NB}GB`)
    expect(volume(512)).toBe(`512${NB}B`)
    expect(volume(1_000)).toBe(`1${NB}kB`)
    expect(volume(2_500_000)).toBe(`2.5${NB}MB`)
    expect(volume(3_100_000_000_000)).toBe(`3.1${NB}TB`)
    expect(volume(0)).toBe(`0${NB}B`)
  })

  it('rolls over at 999.5', () => {
    expect(volume(999_400)).toBe(`999${NB}kB`)
    expect(volume(999_500)).toBe(`1${NB}MB`)
  })
})

describe('latency', () => {
  it('has one decimal below 100 ms and none from 100 ms', () => {
    expect(latency(12.94)).toBe(`12.9${NB}ms`)
    expect(latency(5)).toBe(`5.0${NB}ms`)
    expect(latency(99.9)).toBe(`99.9${NB}ms`)
    expect(latency(100)).toBe(`100${NB}ms`)
    expect(latency(140.4)).toBe(`140${NB}ms`)
  })

  it('does not print 100.0 when a value below 100 rounds up to it', () => {
    expect(latency(99.96)).toBe(`100${NB}ms`)
  })
})

describe('load average and bounds', () => {
  it('prints a load average with two decimals and no unit', () => {
    expect(loadAverage(0.42)).toBe('0.42')
    expect(loadAverage(1)).toBe('1.00')
  })

  it('prints a lower bound and a range', () => {
    expect(lowerBound(6)).toBe(`≥${NB}6`)
    expect(range(1, 100)).toBe('1–100')
    expect(range(1, 100, 1240)).toBe('1–100 of 1,240')
  })

  it('prints an average without ever turning a positive value into zero', () => {
    expect(average(4)).toBe('4')
    expect(average(0)).toBe('0')
    expect(average(0.4)).toBe('0.4')
    expect(average(4.5)).toBe('4.5')
    expect(average(0.30000000000000004)).toBe('0.3')
    expect(average(0.05)).toBe('0.1')
    expect(average(0.049)).toBe('< 0.1')
    expect(average(0.0001)).toBe('< 0.1')
    expect(average(Number.NaN)).toBe('—')
    expect(average(null)).toBe('—')
    for (const value of [0.001, 0.04, 0.05, 0.1, 0.44, 0.96]) expect(average(value)).not.toMatch(/^0(\.0)?$/)
  })
})

describe('age', () => {
  const now = 1_700_000_000_000
  const ago = (seconds: number) => now / 1000 - seconds

  it('is "now" under ten seconds', () => {
    expect(age(ago(0), now)).toBe('now')
    expect(age(ago(9.9), now)).toBe('now')
    expect(age(ago(10), now)).toBe('10 s ago')
  })

  it('steps through seconds, minutes, hours and days', () => {
    expect(age(ago(45), now)).toBe('45 s ago')
    expect(age(ago(59), now)).toBe('59 s ago')
    expect(age(ago(60), now)).toBe('1 min ago')
    expect(age(ago(120), now)).toBe('2 min ago')
    expect(age(ago(3599), now)).toBe('59 min ago')
    expect(age(ago(3600), now)).toBe('1 h ago')
    expect(age(ago(3 * 3600), now)).toBe('3 h ago')
    expect(age(ago(86399), now)).toBe('23 h ago')
    expect(age(ago(86400), now)).toBe('1 d ago')
    expect(age(ago(2 * 86400 + 5), now)).toBe('2 d ago')
  })

  it('treats a timestamp in the future as now', () => {
    expect(age(ago(-30), now)).toBe('now')
  })

  it('says "never" for a missing timestamp rather than "now"', () => {
    expect(ageOrNever(null, now)).toBe('never')
    expect(ageOrNever(undefined, now)).toBe('never')
    expect(ageOrNever(0, now)).toBe('never')
    expect(ageOrNever(ago(120), now)).toBe('2 min ago')
  })

  it('gives the exact time, with seconds, for the tooltip', () => {
    const at = new Date(2026, 10, 14, 16, 20, 5).getTime() / 1000
    expect(ageTitle(at, new Date(2026, 10, 15).getTime())).toBe('14 Nov, 16:20:05')
  })
})

describe('duration', () => {
  it('keeps the two largest units', () => {
    expect(duration(12 * 86400 + 4 * 3600 + 59 * 60)).toBe('12 d 4 h')
    expect(duration(3 * 3600 + 20 * 60 + 30)).toBe('3 h 20 min')
    expect(duration(5 * 60 + 10)).toBe('5 min')
    expect(duration(45)).toBe('45 s')
  })

  it('omits a zero second unit', () => {
    expect(duration(12 * 86400)).toBe('12 d')
    expect(duration(3 * 3600 + 30)).toBe('3 h')
    expect(duration(0)).toBe('0 s')
  })
})

describe('dateTime', () => {
  const now = new Date(2026, 10, 15, 12, 0, 0).getTime()
  const at = (year: number) => new Date(year, 10, 14, 16, 20, 5).getTime() / 1000

  it('omits the year in the current year, on a 24-hour clock', () => {
    expect(dateTime(at(2026), { now })).toBe('14 Nov, 16:20')
    expect(dateTime(new Date(2026, 0, 3, 7, 5).getTime() / 1000, { now })).toBe('3 Jan, 07:05')
  })

  it('adds the year when it is not the current one', () => {
    expect(dateTime(at(2025), { now })).toBe('14 Nov 2025, 16:20')
    expect(dateTime(at(2027), { now })).toBe('14 Nov 2027, 16:20')
  })

  it('adds seconds only on request', () => {
    expect(dateTime(at(2026), { now, seconds: true })).toBe('14 Nov, 16:20:05')
  })

  it('does not use a 12-hour clock after noon or at midnight', () => {
    expect(dateTime(new Date(2026, 10, 14, 0, 5).getTime() / 1000, { now })).toBe('14 Nov, 00:05')
    expect(dateTime(new Date(2026, 10, 14, 23, 59).getTime() / 1000, { now })).toBe('14 Nov, 23:59')
  })
})

describe('axisTimes', () => {
  const now = new Date(2026, 10, 15, 12, 0, 0).getTime()
  const at = (day: number, hours: number, minutes = 0, year = 2026) => new Date(year, 10, day, hours, minutes).getTime() / 1000

  it('uses a 24-hour clock and names the day on the first tick and after midnight', () => {
    expect(axisTimes([at(14, 22, 45), at(14, 23, 30), at(15, 0, 15), at(15, 13, 0)], now))
      .toEqual(['22:45\n14 Nov', '23:30', '00:15\n15 Nov', '13:00'])
  })

  it('labels a multi-day axis by day alone, with the year only outside the current one', () => {
    expect(axisTimes([at(13, 0), at(14, 0), at(15, 0)], now)).toEqual(['13 Nov', '14 Nov', '15 Nov'])
    expect(axisTimes([at(30, 0, 0, 2025), at(31, 0, 0, 2025)], now)).toEqual(['30 Nov 2025', '1 Dec 2025'])
  })
})

describe('mac', () => {
  it('is lower case with colons', () => {
    expect(mac('02:00:5E:10:00:20')).toBe('02:00:5e:10:00:20')
    expect(mac('02-00-5E-10-00-20')).toBe('02:00:5e:10:00:20')
  })
})

describe('plainNumber and measure', () => {
  it('trims trailing zeros up to the allowed decimals and groups thousands', () => {
    expect(plainNumber(2)).toBe('2')
    expect(plainNumber(2.5)).toBe('2.5')
    expect(plainNumber(2.456)).toBe('2.46')
    expect(plainNumber(1234.5, 1)).toBe('1,234.5')
    expect(plainNumber(-3.5, 1)).toBe(`${MINUS}3.5`)
    expect(plainNumber(null)).toBe('—')
  })

  it('puts a no-break space before a unit symbol but not before a percent sign', () => {
    expect(measure(80, 'ms')).toBe(`80${NB}ms`)
    expect(measure(2.5, 's', 1)).toBe(`2.5${NB}s`)
    expect(measure(5, '%')).toBe('5%')
    expect(measure(undefined, 'ms')).toBe('—')
  })
})

describe('dateTimeMs and dateTimeIso', () => {
  const now = new Date(2026, 10, 15, 12, 0, 0).getTime()
  const local = new Date(2026, 10, 14, 16, 20, 5)

  it('formats a millisecond timestamp like dateTime', () => {
    expect(dateTimeMs(local.getTime(), { now })).toBe('14 Nov, 16:20')
    expect(dateTimeMs(local.getTime(), { now, seconds: true })).toBe('14 Nov, 16:20:05')
    expect(dateTimeMs(null)).toBe('—')
  })

  it('formats an ISO string in the viewer time zone and rejects text that is not a date', () => {
    expect(dateTimeIso(local.toISOString(), { now })).toBe('14 Nov, 16:20')
    expect(dateTimeIso('not a date')).toBe('—')
    expect(dateTimeIso('')).toBe('—')
    expect(dateTimeIso(null)).toBe('—')
  })
})

describe('timeOfDay', () => {
  const now = new Date(2026, 10, 15, 12, 0, 0).getTime()

  it('prints the clock alone for a time on the same day', () => {
    expect(timeOfDay(new Date(2026, 10, 15, 8, 5, 40).getTime() / 1000, now)).toBe('08:05')
  })

  it('adds the date when the time is on another day, and prints an unknown time as a dash', () => {
    expect(timeOfDay(new Date(2026, 10, 14, 23, 50, 0).getTime() / 1000, now)).toBe('14 Nov, 23:50')
    expect(timeOfDay(null, now)).toBe('—')
  })
})
