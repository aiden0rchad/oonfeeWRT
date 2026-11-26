import { isDemo } from './mode'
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

/**
 * Who may arrange the shared topology map and pin a placement. Neither touches a router, so an Operator may, as the
 * server allows; a Viewer sees the shared layout and the pins but cannot change them.
 */
export function topologyEditAccess(session?: SessionInfo): { canWrite: boolean; reason: string } {
  if (isDemo) return { canWrite: false, reason: 'This demo is read-only: it cannot change the shared map.' }
  if (session && session.role === 'viewer') {
    return { canWrite: false, reason: 'Your account is read-only. Arranging the shared map and pinning need an Operator, Admin or Owner.' }
  }
  return { canWrite: true, reason: '' }
}
