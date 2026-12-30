import { describe, expect, it } from 'vitest'
import { SETTINGS_INDEX, SETTINGS_SECTIONS, searchSettings } from './settingsIndex'
import type { SettingsSectionID } from './settingsIndex'

const everything = new Set<SettingsSectionID>(SETTINGS_SECTIONS.map((section) => section.id))

describe('settings index', () => {
  it('has an entry for every section, and every entry names a real section', () => {
    for (const section of SETTINGS_SECTIONS) {
      expect(SETTINGS_INDEX.some((entry) => entry.key === `section:${section.id}` && entry.label === section.label)).toBe(true)
    }
    for (const entry of SETTINGS_INDEX) expect(everything.has(entry.tab)).toBe(true)
  })

  it('keeps every key unique, so a result can be told from another', () => {
    const keys = SETTINGS_INDEX.map((entry) => entry.key)
    expect(new Set(keys).size).toBe(keys.length)
  })

  it('ranks a label that starts with the query before one that contains it, and help text last', () => {
    const found = searchSettings('wireless', everything).map((entry) => entry.key)
    expect(found[0]).toBe('section:wireless')
    expect(found.indexOf('wlan-list')).toBeGreaterThan(0)
  })

  it('finds a control by a synonym that is not in its label', () => {
    expect(searchSettings('psk', everything).map((entry) => entry.key)).toContain('wlan-passphrase')
    expect(searchSettings('fw4', everything).map((entry) => entry.key)).toContain('network-zone')
  })

  it('offers only the sections the caller may open, and nothing for an empty query', () => {
    const viewer = new Set<SettingsSectionID>(['network', 'networks', 'wireless', 'groups', 'updates'])
    expect(searchSettings('restore', viewer)).toEqual([])
    expect(searchSettings('   ', everything)).toEqual([])
    expect(searchSettings('restore', everything).every((entry) => entry.tab === 'backups')).toBe(true)
  })

  it('caps the number of results', () => {
    expect(searchSettings('e', everything, 3)).toHaveLength(3)
  })
})
