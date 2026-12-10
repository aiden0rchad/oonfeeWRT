import { useCallback, useEffect, useState } from 'react'
import { api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type { Account as AccountDTO, AccountSession, SessionInfo } from '../lib/api'
import { Age } from '../components/Quantity'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { PropList, PropRow } from '../components/PropertyPanel'
import { Group, Why } from '../components/SettingsParts'
import { dateTime } from '../lib/format'
import { Banner, Button, Field, Notice } from '../components/ui'
import './Accounts.css'

/**
 * My account (opened from the avatar menu): the person's own profile as a property list, the password form, and the
 * sessions signed in as this account on the standard table. Changing the password and revoking a session keep the
 * confirmations they had; a password change still ends every session.
 */
export function Account({
  session,
  onCurrentSessionRevoked,
  onManageAccounts,
}: {
  session: SessionInfo
  onCurrentSessionRevoked: () => void
  /** Owners only: opens Settings, Accounts. */
  onManageAccounts?: () => void
}) {
  const [account, setAccount] = useState<AccountDTO | null>(null)
  const [sessions, setSessions] = useState<AccountSession[]>([])
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState('')
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [confirmRevoke, setConfirmRevoke] = useState<AccountSession | null>(null)

  const load = useCallback(async () => {
    const [accountResult, sessionsResult] = await Promise.allSettled([
      api.account(),
      api.accountSessions(),
    ])
    if (accountResult.status === 'fulfilled') setAccount(accountResult.value.account)
    if (sessionsResult.status === 'fulfilled') setSessions(sessionsResult.value.sessions)
    const failures = [accountResult, sessionsResult]
      .filter((result): result is PromiseRejectedResult => result.status === 'rejected')
      .map((result) => result.reason instanceof Error ? result.reason.message : String(result.reason))
    setError(failures.join(' '))
    setLoaded(true)
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  async function changePassword(event: React.FormEvent) {
    event.preventDefault()
    setError('')
    setNotice('')
    if (newPassword !== confirmPassword) {
      setError('The two new passwords do not match.')
      return
    }
    if (newPassword.length < 12) {
      setError('The new password must be at least 12 characters.')
      return
    }
    setBusy('password')
    try {
      const result = await api.changePassword(currentPassword, newPassword)
      if (!result.ok) throw new Error('the controller did not confirm the password change')
      onCurrentSessionRevoked()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      setBusy('')
    }
  }

  async function revoke(target: AccountSession) {
    setBusy(`session:${target.id}`)
    setError('')
    setNotice('')
    try {
      const result = await api.revokeAccountSession(target.id)
      if (!result.ok) throw new Error('the controller did not confirm session revocation')
      if (target.current || result.signed_out) {
        onCurrentSessionRevoked()
        return
      }
      setSessions((current) => current.filter((item) => item.id !== target.id))
      setAccount((current) => current
        ? { ...current, active_session_count: Math.max(0, current.active_session_count - 1) }
        : current)
      setNotice('Session revoked.')
      setConfirmRevoke(null)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBusy('')
    }
  }

  const revokeButton = (item: AccountSession) => (
    <Button
      aria-label={item.current ? 'Revoke current session and sign out' : `Revoke session from ${item.peer_address || 'unknown peer'}`}
      disabled={busy !== '' || isDemo}
      onClick={() => setConfirmRevoke(item)}
    >
      Revoke
    </Button>
  )
  const columns: Column<AccountSession>[] = [
    {
      key: 'peer',
      header: 'Session',
      width: 200,
      required: true,
      render: (item) => <span className="account-face"><strong>{item.current ? 'This session' : item.peer_address || 'Unknown peer'}</strong>{item.current && <span className="account-you">Current</span>}</span>,
    },
    { key: 'address', header: 'Address', kind: 'ip', priority: 2, render: (item) => item.peer_address || 'Unavailable' },
    { key: 'active', header: 'Last active', kind: 'age', render: (item) => <Age seconds={item.last_seen_at} />, sortBy: (item) => item.last_seen_at },
    { key: 'expires', header: 'Expires', width: 168, priority: 2, render: (item) => dateTime(item.expires_at), sortBy: (item) => item.expires_at },
    { key: 'revoke', header: 'Revoke', width: 96, render: revokeButton },
  ]

  if (!loaded) return <div role="status">Loading account…</div>

  return (
    <div className="account-page settings-sections">
      {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
      {notice && <div role="status"><Banner tone="accent">{notice}</Banner></div>}

      <Group
        title="Profile"
        actions={onManageAccounts && (
          <a className="account-link" href="/settings?section=accounts" onClick={(event) => {
            if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
            event.preventDefault()
            onManageAccounts()
          }}>Manage accounts</a>
        )}
      >
        <PropList>
          <PropRow label="Username">{account?.username ?? session.username}</PropRow>
          <PropRow label="Role">{account?.role_label ?? session.role_label}</PropRow>
          <PropRow label="Status">{account?.enabled === false ? 'Disabled' : 'Enabled'}</PropRow>
        </PropList>
      </Group>

      <Group title="Change password" description={isDemo ? 'The demo has no real account, so this form is switched off.' : undefined}>
        <form className="account-form" aria-busy={busy === 'password'} onSubmit={changePassword}>
          <Field
            label="Current password"
            type="password"
            value={currentPassword}
            autoComplete="current-password"
            disabled={busy !== ''}
            required
            onChange={(event) => setCurrentPassword(event.target.value)}
          />
          <Field
            label="New password"
            type="password"
            value={newPassword}
            autoComplete="new-password"
            minLength={12}
            disabled={busy !== ''}
            required
            onChange={(event) => setNewPassword(event.target.value)}
          />
          <Field
            label="Repeat new password"
            type="password"
            value={confirmPassword}
            autoComplete="new-password"
            minLength={12}
            disabled={busy !== ''}
            required
            onChange={(event) => setConfirmPassword(event.target.value)}
          />
          <p className="account-help">
            Changing the password ends every session, including this one. Sign in again with the new password.
          </p>
          <div><Button type="submit" kind="primary" disabled={busy !== '' || !currentPassword || !newPassword || !confirmPassword}>
            {busy === 'password' ? 'Changing…' : 'Change password and sign out'}
          </Button></div>
        </form>
      </Group>

      <Group
        title={`Active sessions · ${sessions.length}`}
        description={<>
          Review where this account is signed in and revoke access you do not recognize.{' '}
          <Why label="About controller sessions" title="Controller sessions">
            Session records live in controller memory. Restarting the controller invalidates all sessions. Peer addresses identify the connection seen by the controller and may be a proxy address.
          </Why>
        </>}
      >
        <DataGrid
          tableLabel="Active sessions"
          noun="sessions"
          rows={sessions}
          rowKey={(item) => item.id}
          columns={columns}
          list={{ state: 'revoke', facts: ['active', 'expires'] }}
          empty="No active sessions."
        />
        {confirmRevoke && (
          <Notice
            tone={confirmRevoke.current ? 'critical' : 'warning'}
            component="Session revocation"
            summary={confirmRevoke.current
              ? 'Revoke the current session and sign out now?'
              : `Revoke the session from ${confirmRevoke.peer_address || 'the unknown peer'}?`}
            details="Revocation is immediate and cannot be undone. It does not change the account password."
            defaultOpen
            actions={<>
              <Button
                disabled={busy !== ''}
                onClick={() => void revoke(confirmRevoke)}
              >
                {busy ? 'Revoking…' : confirmRevoke.current ? 'Revoke current session and sign out' : `Revoke ${confirmRevoke.peer_address || 'session'}`}
              </Button>
              <Button disabled={busy !== ''} onClick={() => setConfirmRevoke(null)}>Keep session</Button>
            </>}
          />
        )}
      </Group>
    </div>
  )
}
