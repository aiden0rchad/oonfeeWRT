import { describe, expect, it } from 'vitest'
import type { Client, Device } from './api'
import { clientEntries, deviceEntries, searchPalette } from './paletteSearch'
import type { PaletteEntry } from './paletteSearch'

const screen = (label: string, terms: string[] = []): PaletteEntry => ({
  key: `screen:${label}`, group: 'screens', label, detail: 'Workspace', terms, target: { type: 'screen', screen: label.toLowerCase() },
})
const device = (id: number, name: string, over: Partial<Device> = {}): Device => ({
  id, mac: `02:00:00:00:00:0${id}`, name, host: `192.0.2.${id}`, role: 'ap', adopted: true, adopted_at: 1, class: null,
  firmware: '24.10', last_seen: 1, poll_state: 'ok', status: 'online', ...over,
})
const client = (mac: string, name: string, over: Partial<Client> = {}): Client => ({
  mac, name, first_seen: 1, last_seen: 2, blocked: false, connection: 'unknown', online: true, scope: 'local', ...over,
})
const labels = (entries: PaletteEntry[], query: string, group = 0) =>
  searchPalette(entries, query)[group]?.matches.map((match) => match.entry.label) ?? []

describe('searchPalette', () => {
  it('lists every screen in the given order, and nothing else, for an empty query', () => {
    const screens = Array.from({ length: 12 }, (_, index) => screen(`Screen ${index}`))
    const groups = searchPalette([...screens, ...deviceEntries([device(1, 'Gateway')])], '   ')
    expect(groups).toHaveLength(1)
    expect(groups[0].id).toBe('screens')
    expect(groups[0].matches.map((match) => match.entry.label)).toEqual(screens.map((entry) => entry.label))
    expect(groups[0].total).toBe(12)
  })

  it('ranks whole text, then start, then word start, then inside, then letters in order', () => {
    const entries = deviceEntries([
      device(1, 'Lab printer stand'),
      device(2, 'Sprint board'),
      device(3, 'Printer'),
      device(4, 'Print server'),
      device(5, 'Garden relay'),
    ])
    expect(labels(entries, 'printer')).toEqual(['Printer', 'Lab printer stand', 'Print server'])
    expect(labels(entries, 'print')).toEqual(['Print server', 'Printer', 'Lab printer stand', 'Sprint board'])
    // "pse" is in no name as written; only one has those letters in order.
    expect(labels(entries, 'pse')).toEqual(['Print server'])
    // A match as written always outranks letters in order, which need three
    // letters and the start of a word.
    expect(labels(entries, 'srd')).toEqual(['Sprint board'])
    expect(labels(entries, 'st')).toEqual(['Lab printer stand'])
    expect(labels(entries, 'rin')).toEqual(['Lab printer stand', 'Print server', 'Printer', 'Sprint board'])
    // One letter that appears nowhere is not a match.
    expect(searchPalette(deviceEntries([device(1, 'Gateway', { host: '' })]), 'q')).toEqual([])
  })

  it('matches a term other than the label and reports no highlight range for it', () => {
    const entries = clientEntries([client('02:aa:bb:cc:dd:ee', 'Kitchen camera', { ipv4: '192.0.2.77', group: 'cameras', fixed_ip: '192.0.2.200' })])
    for (const query of ['192.0.2.77', 'CAMERAS', '2.200']) {
      const [group] = searchPalette(entries, query)
      expect(group.matches[0].entry.label).toBe('Kitchen camera')
    }
    expect(searchPalette(entries, '192.0.2.77')[0].matches[0].range).toBeNull()
    expect(searchPalette(entries, 'CAM')[0].matches[0].range).toEqual([8, 11])
  })

  it('marks the query in the detail line too, wherever it occurs, independently of the name', () => {
    const entries = clientEntries([
      client('02:aa:bb:cc:dd:ee', 'Kitchen camera', { ipv4: '192.0.2.77', group: 'cameras' }),
      client('02:11:22:33:44:55', 'Hall 192 sensor', { ipv4: '192.0.2.8' }),
    ])
    // Only in the detail line ('192.0.2.77 · cameras · Online').
    const addressOnly = searchPalette(entries, '192.0.2.77')[0].matches[0]
    expect(addressOnly.range).toBeNull()
    expect(addressOnly.detailRange).toEqual([0, 10])
    // Only in the name.
    const nameOnly = searchPalette(entries, 'kitchen')[0].matches[0]
    expect(nameOnly.range).toEqual([0, 7])
    expect(nameOnly.detailRange).toBeNull()
    // In both, case-insensitively.
    const both = searchPalette(entries, 'CAM')[0].matches[0]
    expect(both.range).toEqual([8, 11])
    expect(both.detailRange).toEqual([13, 16])
    const name = searchPalette(entries, '192')[0].matches.find((match) => match.entry.label === 'Hall 192 sensor')!
    expect(name.range).toEqual([5, 8])
    expect(name.detailRange).toEqual([0, 3])
    // A MAC typed without its colons matches, and has nothing to mark.
    const mac = searchPalette(entries, 'aabb')[0].matches[0]
    expect(mac.entry.label).toBe('Kitchen camera')
    expect(mac.detailRange).toBeNull()
    // The empty query marks nothing.
    expect(searchPalette([screen('Settings')], '')[0].matches[0]).toMatchObject({ range: null, detailRange: null })
  })

  it('matches a MAC typed with any separators or none, and not a non-MAC term by its digits', () => {
    const entries = clientEntries([
      client('02:aa:bb:cc:dd:ee', 'Camera'),
      client('02:11:22:33:44:55', 'Printer', { ipv4: '10.0.170.187' }),
    ])
    for (const query of ['aabb', 'AA-BB', 'aa:bb:cc', '02aa.bbcc.ddee', 'ddee']) {
      expect(labels(entries, query)).toEqual(['Camera'])
    }
    // 170.187 is "aa.bb" in decimal only; hex digits are compared with MACs alone.
    expect(labels(entries, 'aabb')).not.toContain('Printer')
    // The start of a MAC outranks the same digits found further in.
    const pair = clientEntries([client('aa:02:aa:bb:cc:dd', 'A inside'), client('02:aa:bb:cc:dd:ee', 'B start')])
    expect(labels(pair, '02aabbccddee')).toEqual(['B start'])
    expect(labels(pair, '02aabbccdd')).toEqual(['B start', 'A inside'])
  })

  it('puts online before offline at equal strength, then orders by name; screens keep their order', () => {
    const devices = deviceEntries([
      device(1, 'AP zulu', { status: 'offline' }),
      device(2, 'AP mike'),
      device(3, 'AP alpha', { status: 'offline' }),
      device(4, 'AP bravo'),
    ])
    expect(labels(devices, 'ap')).toEqual(['AP bravo', 'AP mike', 'AP alpha', 'AP zulu'])
    expect(labels([screen('Settings'), screen('Accounts'), screen('Statistics')], 's')).toEqual(['Settings', 'Statistics', 'Accounts'])
    // At one strength, the name outranks a match in the group or an address.
    const studio = clientEntries([
      client('02:00:00:00:02:01', 'Design laptop', { group: 'Studio' }),
      client('02:00:00:00:02:02', 'Studio printer', { group: 'Studio', online: false }),
    ])
    expect(labels(studio, 'stu')).toEqual(['Studio printer', 'Design laptop'])
    expect(studio[0].detail).toBe('02:00:00:00:02:01 · Studio · Online')
  })

  it('returns groups in fixed order, omits empty ones, caps each and reports the uncapped total', () => {
    const entries = [
      ...clientEntries(Array.from({ length: 11 }, (_, index) => client(`02:00:00:00:01:${String(index).padStart(2, '0')}`, `Node ${index}`))),
      ...deviceEntries([device(1, 'Node gateway')]),
      screen('Dashboard'),
    ]
    const groups = searchPalette(entries, 'node')
    expect(groups.map((group) => group.id)).toEqual(['devices', 'clients'])
    expect(groups[1].matches).toHaveLength(8)
    expect(groups[1].total).toBe(11)
    expect(searchPalette(entries, 'node', 3)[1].matches).toHaveLength(3)
    expect(searchPalette(entries, 'nothing matches this')).toEqual([])
  })
})

describe('palette entries', () => {
  it('names a device or client by its MAC when it has no name, and carries the target', () => {
    const [unnamed] = deviceEntries([device(7, '', { mac: '02:00:00:00:00:07', status: 'offline' })])
    expect(unnamed.label).toBe('02:00:00:00:00:07')
    expect(unnamed.online).toBe(false)
    expect(unnamed.target).toEqual({ type: 'device', id: 7 })
    const row = client('02:AA:00:00:00:01', '', { online: false })
    const [entry] = clientEntries([row])
    expect(entry.label).toBe('02:AA:00:00:00:01')
    // Keyed by the stored spelling: an old database's case-only duplicate is a second entry, not a collision.
    expect(clientEntries([row, client('02:aa:00:00:00:01', 'Sibling')]).map((e) => e.key)).toEqual(['client:02:AA:00:00:00:01', 'client:02:aa:00:00:00:01'])
    expect(entry.detail).toBe('Offline')
    expect(entry.target).toEqual({ type: 'client', client: row })
  })
})
