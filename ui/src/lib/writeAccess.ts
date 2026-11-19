import { isDemo } from './api'
import type { SessionInfo } from './api'

/**
 * Who may change the site model and send it to the routers. The server needs an
 * Admin or Owner for every desired-state write, Preview and Apply; this is the
 * same rule, said before a click instead of after a refusal. The demo build
 * refuses every write whoever is signed in. With no session (a screen rendered
 * on its own) nothing is withheld.
 */
export function settingsWriteAccess(session?: SessionInfo): { canWrite: boolean; reason: string } {
  if (isDemo) return { canWrite: false, reason: 'This demo is read-only: it cannot change a router or any setting.' }
  if (session && session.role !== 'owner' && session.role !== 'admin') {
    return {
      canWrite: false,
      reason: 'Your account is read-only here. Changing and applying site settings needs an Admin or Owner.',
    }
  }
  return { canWrite: true, reason: '' }
}
