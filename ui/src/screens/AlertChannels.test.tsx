import { expect, it } from 'vitest'
import { channelDisclosure } from './AlertChannels'

it.each(['ntfy', 'telegram'] as const)('discloses port and WireGuard details sent through %s', (kind) => {
  const text = channelDisclosure(kind, 'ntfy.sh').join(' ')
  expect(text).toContain('port names')
  expect(text).toContain('MAC addresses seen on a ghost port')
  expect(text).toContain("each stale peer's interface")
  expect(text).toContain('first 8 characters of its public key')
})

it('keeps the push disclosure specific to its smaller payload', () => {
  expect(channelDisclosure('webpush', '').join(' ')).not.toMatch(/ghost port|public key/)
})
