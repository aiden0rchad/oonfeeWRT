import type { SessionInfo } from '../lib/api'
import { Account } from './Account'

/**
 * My account, opened from the avatar menu. It is a page of its own and not a rail destination; the top bar names it.
 * Managing every account is a Settings section for owners, linked from the profile.
 */
export function AccountsPage({
  session,
  onCurrentSessionRevoked,
  onManageAccounts,
}: {
  session: SessionInfo
  onCurrentSessionRevoked: () => void
  onManageAccounts?: () => void
}) {
  return <div className="settings-page">
    <Account
      session={session}
      onCurrentSessionRevoked={onCurrentSessionRevoked}
      onManageAccounts={session.role === 'owner' ? onManageAccounts : undefined}
    />
  </div>
}
