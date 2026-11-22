import { describe, expect, it } from 'vitest'
import { openIncidentMark, type AlertIncident } from './alerts'

const open = (id: number, urgency: string) => ({ id, state: 'firing', urgency } as unknown as AlertIncident)

describe('openIncidentMark', () => {
  it('says "all" only when every open incident has the same urgency, not merely the same rank', () => {
    // An urgency from a newer controller ranks with critical, so it is never played down, but it is not critical.
    expect(openIncidentMark({ incidents: [open(1, 'critical'), open(2, 'severe')] }))
      .toEqual({ tone: 'critical', word: 'Critical', text: '2 alert incidents are open, the most urgent critical' })
    expect(openIncidentMark({ incidents: [open(1, 'warning'), open(2, 'warning')] }))
      .toEqual({ tone: 'warning', word: 'Warning', text: '2 alert incidents are open, all warning' })
  })
  it('names the urgency unknown when some open incidents are only counted', () => {
    expect(openIncidentMark({ incidents: [open(1, 'info')], counts: { open_incidents: 3 } }))
      .toEqual({ tone: 'critical', word: 'Urgency unknown', text: '3 alert incidents are open; the urgency of 2 is not known' })
    expect(openIncidentMark({ incidents: [], counts: { open_incidents: 0 } })).toBeNull()
  })
})
