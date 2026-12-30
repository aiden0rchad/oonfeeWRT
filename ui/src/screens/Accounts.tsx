import { useCallback, useContext, useEffect, useId, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import type {
  Account,
  AccountRole,
  AccountRoleOption,
  AccountSession,
  SessionInfo,
} from '../lib/api'
import { Age } from '../components/Quantity'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { Group, Why } from '../components/SettingsParts'
import { dateTime, decimal } from '../lib/format'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { Banner, Button, Field, Notice, Status } from '../components/ui'
import './Accounts.css'

type PendingOperation =
  | { type: 'create'; username: string; role: AccountRole }
  | { type: 'role'; accountID: number; username: string; role: AccountRole }
  | { type: 'enabled'; accountID: number; username: string; enabled: boolean }
  | { type: 'password'; accountID: number; username: string }
  | { type: 'delete'; accountID: number; username: string }
  | { type: 'revoke-session'; accountID: number; username: string; sessionID: string; peer: string }
  | { type: 'revoke-sessions'; accountID: number; username: string }

type AccountAction =
  | { type: 'role'; account: Account; role: AccountRole }
  | { type: 'enabled'; account: Account }
  | { type: 'password'; account: Account }
  | { type: 'delete'; account: Account }
  | { type: 'sessions'; account: Account }

const fallbackRoles: AccountRoleOption[] = [
  { value: 'owner', label: 'Owner', description: 'Full controller and account administration.' },
  { value: 'admin', label: 'Administrator', description: 'Full network administration without account ownership.' },
  { value: 'operator', label: 'Operator', description: 'Operate the network without administrative account changes.' },
  { value: 'viewer', label: 'Read only', description: 'View controller state without mutations.' },
]

function operationLabel(operation: PendingOperation) {
  switch (operation.type) {
    case 'create': return `create “${operation.username}”`
    case 'role': return `change “${operation.username}” to ${operation.role}`
    case 'enabled': return `${operation.enabled ? 'enable' : 'disable'} “${operation.username}”`
    case 'password': return `reset the password for “${operation.username}”`
    case 'delete': return `delete “${operation.username}”`
    case 'revoke-session': return `revoke ${operation.peer} for “${operation.username}”`
    case 'revoke-sessions': return `revoke every session for “${operation.username}”`
  }
}

/** The one enabled owner left: the controller refuses to demote, disable or delete it, and the page says so up front. */
function isLastEnabledOwner(account: Account, accounts: Account[]) {
  return account.role === 'owner' && account.enabled &&
    accounts.filter((item) => item.role === 'owner' && item.enabled).length === 1
}
const LAST_OWNER_REASON = 'This is the last enabled owner, so it cannot be demoted, disabled or deleted. Make another account an owner first.'

/**
 * Settings, Accounts (owner only): the controller's accounts on the standard table; a row opens the account in the
 * property panel, where its role, access, password and sessions are changed. Every action keeps the step-up password
 * confirmation the controller asks for (HTTP 428), and none runs without its own named confirmation.
 */
export function Accounts({
  session,
  onSessionChange,
  onCurrentSessionRevoked,
}: {
  session: SessionInfo
  onSessionChange: (session: SessionInfo) => void
  onCurrentSessionRevoked: () => void
}) {
  const mode = usePanelMode()
  const [accounts, setAccounts] = useState<Account[]>([])
  const [roles, setRoles] = useState<AccountRoleOption[]>(fallbackRoles)
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState('')
  // An account's id, 'new' for the create form, or null.
  const [open, setOpen] = useState<number | 'new' | null>(null)
  const [action, setAction] = useState<AccountAction | null>(null)
  const [accountSessions, setAccountSessions] = useState<AccountSession[]>([])
  const [createUsername, setCreateUsername] = useState('')
  const [createRole, setCreateRole] = useState<AccountRole>('viewer')
  const [createPassword, setCreatePassword] = useState('')
  const [createConfirm, setCreateConfirm] = useState('')
  const [resetPassword, setResetPassword] = useState('')
  const [resetConfirm, setResetConfirm] = useState('')
  const [pending, setPending] = useState<PendingOperation | null>(null)
  const [reauthenticated, setReauthenticated] = useState(false)
  const [reauthPassword, setReauthPassword] = useState('')
  const noop = useCallback(() => {}, [])

  const refresh = useCallback(async () => {
    try {
      const response = await api.accounts()
      setAccounts(response.accounts)
      setRoles(response.roles.length ? response.roles : fallbackRoles)
      setError('')
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setLoaded(true)
    }
  }, [])

  useEffect(() => {
    void refresh()
  }, [refresh])

  function requireReauthentication(cause: unknown, operation: PendingOperation) {
    if (!(cause instanceof ApiError && cause.status === 428)) return false
    setPending(operation)
    setReauthenticated(false)
    setCreatePassword('')
    setCreateConfirm('')
    setResetPassword('')
    setResetConfirm('')
    setError('Confirm your current password before this owner action. The action has not run.')
    return true
  }

  async function refreshCurrentSession(accountID: number) {
    if (accountID !== session.admin_id) return
    try {
      onSessionChange(await api.session())
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 401) onCurrentSessionRevoked()
    }
  }

  async function run(operation: PendingOperation, password = '') {
    setBusy(operation.type)
    setError('')
    setNotice('')
    try {
      switch (operation.type) {
        case 'create':
          if (password.length < 12) throw new Error('The password must be at least 12 characters.')
          await api.createAccount(operation.username, password, operation.role)
          setCreateUsername('')
          setAction(null)
          setOpen(null)
          break
        case 'role':
          if ((await api.setAccountRole(operation.accountID, operation.role)).signed_out) {
            onCurrentSessionRevoked()
            return
          }
          await refreshCurrentSession(operation.accountID)
          setAction(null)
          break
        case 'enabled':
          if ((await api.setAccountEnabled(operation.accountID, operation.enabled)).signed_out) {
            onCurrentSessionRevoked()
            return
          }
          await refreshCurrentSession(operation.accountID)
          setAction(null)
          break
        case 'password': {
          if (password.length < 12) throw new Error('The password must be at least 12 characters.')
          const resetResult = await api.resetAccountPassword(operation.accountID, password)
          if (resetResult.signed_out) {
            onCurrentSessionRevoked()
            return
          }
          setAction(null)
          break
        }
        case 'delete': {
          const deleteResult = await api.deleteAccount(operation.accountID)
          if (deleteResult.signed_out) {
            onCurrentSessionRevoked()
            return
          }
          setAction(null)
          setOpen(null)
          break
        }
        case 'revoke-session': {
          const result = await api.revokeManagedAccountSession(operation.accountID, operation.sessionID)
          const current = accountSessions.find((item) => item.id === operation.sessionID)?.current
          if (current || result.signed_out) {
            onCurrentSessionRevoked()
            return
          }
          setAccountSessions((items) => items.filter((item) => item.id !== operation.sessionID))
          break
        }
        case 'revoke-sessions': {
          const result = await api.revokeManagedAccountSessions(operation.accountID)
          if (result.signed_out) {
            onCurrentSessionRevoked()
            return
          }
          setAccountSessions([])
          break
        }
      }
      setPending(null)
      setReauthenticated(false)
      setNotice(`${operationLabel(operation)} completed.`)
      await refresh()
    } catch (cause) {
      if (!requireReauthentication(cause, operation)) {
        setError(cause instanceof Error ? cause.message : String(cause))
      }
    } finally {
      if (operation.type === 'create') {
        setCreatePassword('')
        setCreateConfirm('')
      }
      if (operation.type === 'password') {
        setResetPassword('')
        setResetConfirm('')
      }
      setBusy('')
    }
  }

  async function reauthenticate(event: React.FormEvent) {
    event.preventDefault()
    setBusy('reauth')
    setError('')
    try {
      await api.reauthenticate(reauthPassword)
      setReauthenticated(true)
      setNotice(`Identity confirmed. Explicitly retry ${pending ? operationLabel(pending) : 'the action'}.`)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setReauthPassword('')
      setBusy('')
    }
  }

  async function loadSessions(account: Account) {
    setBusy('sessions')
    setError('')
    try {
      const response = await api.managedAccountSessions(account.id)
      setAccountSessions(response.sessions)
      setAction({ type: 'sessions', account })
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setBusy('')
    }
  }

  function cancelPending() {
    setPending(null)
    setReauthenticated(false)
    setReauthPassword('')
    setCreatePassword('')
    setCreateConfirm('')
    setResetPassword('')
    setResetConfirm('')
    setError('')
  }

  /** Closing the panel drops whatever it held: an unconfirmed action, a typed password, a waiting step-up. */
  function closePanel() {
    if (busy !== '') return
    if (pending) cancelPending()
    setAction(null)
    setAccountSessions([])
    setResetPassword('')
    setResetConfirm('')
    setCreatePassword('')
    setCreateConfirm('')
    setOpen(null)
  }

  /** Another account or the create form opens fresh: a finished action's notice belongs to the panel it ran in. */
  function openPanel(next: number | 'new') {
    setAction(null)
    setNotice('')
    setOpen(next)
  }

  const account = typeof open === 'number' ? accounts.find((item) => item.id === open) : undefined
  const messages = <>
    {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
    {notice && <div role="status"><Banner tone="accent">{notice}</Banner></div>}
  </>
  const panelOpen = open === 'new' || account !== undefined

  const columns: Column<Account>[] = [
    {
      key: 'name',
      header: 'Name',
      width: 200,
      required: true,
      render: (item) => <span className="account-face"><strong data-account={item.id}>{item.username}</strong>{item.id === session.admin_id && <span className="account-you">You</span>}</span>,
      sortBy: (item) => item.username.toLocaleLowerCase(),
    },
    { key: 'role', header: 'Role', width: 140, render: (item) => item.role_label, sortBy: (item) => item.role_label },
    {
      key: 'state',
      header: 'State',
      kind: 'state',
      render: (item) => item.enabled ? 'Enabled' : <Status value="disabled" word="Disabled" tone="warning" />,
      sortBy: (item) => item.enabled ? 0 : 1,
    },
    {
      key: 'sessions',
      header: 'Sessions',
      kind: 'number',
      priority: 2,
      render: (item) => decimal(item.active_session_count),
      sortBy: (item) => item.active_session_count,
    },
    {
      key: 'login',
      header: 'Last sign-in',
      kind: 'age',
      render: (item) => item.last_login_at ? <Age seconds={item.last_login_at} /> : 'Never',
      sortBy: (item) => item.last_login_at ?? 0,
    },
  ]

  if (!loaded) return <div role="status">Loading accounts…</div>

  return (
    <div className="settings-sections">
      <Group
        title={`Accounts · ${accounts.length}`}
        anchor="accounts-list"
        description={<>
          Only owners can administer controller accounts.{' '}
          <Why label="About account authorization" title="Account authorization">
            This section is a convenience, not the security boundary. The controller checks the signed-in account role on every request and records account changes in the audit history.
          </Why>
        </>}
        actions={<Button kind="primary" disabled={busy !== '' || Boolean(pending)} onClick={() => openPanel('new')}>Add an account</Button>}
      >
        {!panelOpen && messages}
        <DataGrid
          tableLabel="Controller accounts"
          noun="accounts"
          rows={accounts}
          rowKey={(item) => String(item.id)}
          columns={columns}
          list={{ state: 'state', facts: ['role', 'login'] }}
          empty="No accounts returned."
          onRowClick={(item) => { if (busy === '' && !pending && (open !== item.id)) openPanel(item.id) }}
          panel={{
            key: account ? String(account.id) : null,
            docked: mode === 'docked',
            onFollow: (item) => { if (busy === '' && !pending && !action) openPanel(item.id) },
            onClose: closePanel,
            onOrder: noop,
          }}
        />
      </Group>

      {open === 'new' && (
        <AccountPanelFrame name="Add an account" rowID={null} onClose={closePanel} footer={
          <Button type="submit" form="account-create-form" kind="primary" disabled={busy !== '' || !createUsername || !createPassword || !createConfirm || Boolean(pending && (!reauthenticated || pending.type !== 'create'))}>
            {busy === 'create' ? 'Creating…' : pending?.type === 'create' && reauthenticated ? `Retry create “${pending.username}”` : 'Create account'}
          </Button>
        }>
          {messages}
          {pending && <ReauthNotice pending={pending} busy={busy} reauthenticated={reauthenticated} reauthPassword={reauthPassword}
            onPassword={setReauthPassword} onSubmit={reauthenticate} onCancel={cancelPending} onRetry={() => void run(pending)} />}
          <form
            id="account-create-form"
            className="account-form"
            onSubmit={(event) => {
              event.preventDefault()
              if (createPassword !== createConfirm) {
                setError('The two passwords do not match.')
                return
              }
              const operation = pending?.type === 'create' && reauthenticated
                ? pending
                : { type: 'create' as const, username: createUsername, role: createRole }
              void run(operation, createPassword)
            }}
          >
            <Field
              label="Username"
              value={createUsername}
              autoComplete="off"
              disabled={busy !== '' || pending?.type === 'create'}
              required
              onChange={(event) => setCreateUsername(event.target.value)}
            />
            <RolePicker label="Role" roles={roles} value={createRole} disabled={busy !== '' || pending?.type === 'create'} onChange={setCreateRole} />
            <Field label="Password" type="password" value={createPassword} autoComplete="new-password" minLength={12} disabled={busy !== '' || Boolean(pending && !reauthenticated)} required onChange={(event) => setCreatePassword(event.target.value)} />
            <Field label="Repeat password" type="password" value={createConfirm} autoComplete="new-password" minLength={12} disabled={busy !== '' || Boolean(pending && !reauthenticated)} required onChange={(event) => setCreateConfirm(event.target.value)} />
          </form>
        </AccountPanelFrame>
      )}
      {account && (
        <AccountPanelFrame
          key={account.id}
          name={account.username}
          rowID={account.id}
          meta={<><span>{account.role_label}</span><span>{account.enabled ? 'Enabled' : 'Disabled'}</span></>}
          onClose={closePanel}
        >
          {messages}
          {pending && <ReauthNotice pending={pending} busy={busy} reauthenticated={reauthenticated} reauthPassword={reauthPassword}
            onPassword={setReauthPassword} onSubmit={reauthenticate} onCancel={cancelPending} onRetry={() => void run(pending)} />}
          <PanelSection title="Account">
            <PropList>
              <PropRow label="Username">{account.username}{account.id === session.admin_id && <span className="account-you">You</span>}</PropRow>
              <PropRow label="Role">{account.role_label}</PropRow>
              <PropRow label="Status">{account.enabled ? 'Enabled' : 'Disabled'}</PropRow>
              <PropRow label="Active sessions">{decimal(account.active_session_count)}</PropRow>
              <PropRow label="Last sign-in">{account.last_login_at ? <Age seconds={account.last_login_at} /> : 'Never'}</PropRow>
            </PropList>
          </PanelSection>
          <PanelSection title="Change this account">
            <div className="account-actions">
              <Button disabled={busy !== '' || Boolean(pending)} onClick={() => setAction({ type: 'role', account, role: account.role })}>Role</Button>
              <Button disabled={busy !== '' || Boolean(pending) || (account.enabled && isLastEnabledOwner(account, accounts))} onClick={() => setAction({ type: 'enabled', account })}>{account.enabled ? 'Disable' : 'Enable'}</Button>
              <Button disabled={busy !== '' || Boolean(pending)} onClick={() => setAction({ type: 'password', account })}>Reset password</Button>
              <Button disabled={busy !== '' || Boolean(pending)} onClick={() => void loadSessions(account)}>Sessions</Button>
              <Button disabled={busy !== '' || Boolean(pending) || isLastEnabledOwner(account, accounts)} onClick={() => setAction({ type: 'delete', account })}>Delete</Button>
            </div>
            {isLastEnabledOwner(account, accounts) && <p className="account-reason" role="note">{LAST_OWNER_REASON}</p>}
            {action && <AccountAction
              action={action}
              roles={roles}
              sessions={accountSessions}
              busy={busy}
              pending={pending}
              reauthenticated={reauthenticated}
              lastOwner={isLastEnabledOwner(account, accounts)}
              resetPassword={resetPassword}
              resetConfirm={resetConfirm}
              onResetPassword={setResetPassword}
              onResetConfirm={setResetConfirm}
              onRole={(role) => setAction(action.type === 'role' ? { ...action, role } : action)}
              onClose={() => {
                setAction(null)
                setAccountSessions([])
                setResetPassword('')
                setResetConfirm('')
              }}
              onRun={(operation, password) => void run(operation, password)}
            />}
          </PanelSection>
        </AccountPanelFrame>
      )}
    </div>
  )
}

/** The property panel of one account (or of the create form): reports itself to the top bar and hands focus back to its row. */
function AccountPanelFrame({
  name, meta, rowID, onClose, footer, children,
}: {
  name: string
  meta?: React.ReactNode
  rowID: number | null
  onClose: () => void
  footer?: React.ReactNode
  children: React.ReactNode
}) {
  const reportOpen = useContext(OpenPanelContext)
  const closePanel = useRef(onClose)
  closePanel.current = onClose
  useEffect(() => {
    reportOpen({ name, close: () => closePanel.current() })
    return () => reportOpen(null)
  }, [name, reportOpen])
  const focusRow = useCallback(() => {
    const page = document.querySelector<HTMLElement>('.settings-content')
    if (!page) return false
    const own = rowID === null
      ? null
      : page.querySelector<HTMLElement>(`[data-account="${CSS.escape(String(rowID))}"]`)?.closest<HTMLElement>('tr[data-row]') ?? null
    return focusSubjectRow(page, own, true)
  }, [rowID])
  return (
    <PropertyPanel name={name} meta={meta} onClose={onClose} focusRow={focusRow} footer={footer}>
      {children}
    </PropertyPanel>
  )
}

function ReauthNotice({
  pending, busy, reauthenticated, reauthPassword, onPassword, onSubmit, onCancel, onRetry,
}: {
  pending: PendingOperation
  busy: string
  reauthenticated: boolean
  reauthPassword: string
  onPassword: (value: string) => void
  onSubmit: (event: React.FormEvent) => void
  onCancel: () => void
  onRetry: () => void
}) {
  return (
    <Notice
      tone="warning"
      component="Owner reauthentication"
      summary={reauthenticated
        ? `Identity confirmed. ${operationLabel(pending)} has not run.`
        : `${operationLabel(pending)} needs your current password.`}
      details="The password is sent only for this reauthentication request, cleared from the form immediately, and never cached. Reauthentication does not retry the owner action automatically."
      defaultOpen
      actions={reauthenticated ? (
        pending.type === 'create' || pending.type === 'password' ? (
          <span>Re-enter the new account password below, then use the named Retry button.</span>
        ) : <>
          <Button disabled={busy !== ''} onClick={onRetry}>
            {busy ? 'Retrying…' : `Retry ${operationLabel(pending)}`}
          </Button>
          <Button disabled={busy !== ''} onClick={onCancel}>Cancel action</Button>
        </>
      ) : (
        <form className="account-reauth" onSubmit={onSubmit}>
          <Field
            label="Current password"
            type="password"
            value={reauthPassword}
            autoComplete="current-password"
            disabled={busy !== ''}
            required
            onChange={(event) => onPassword(event.target.value)}
          />
          <div className="account-actions">
            <Button type="submit" kind="primary" disabled={busy !== '' || !reauthPassword}>
              {busy === 'reauth' ? 'Confirming…' : 'Confirm identity'}
            </Button>
            <Button disabled={busy !== ''} onClick={onCancel}>Cancel action</Button>
          </div>
        </form>
      )}
    />
  )
}

function AccountAction({
  action,
  roles,
  sessions,
  busy,
  pending,
  reauthenticated,
  lastOwner,
  resetPassword,
  resetConfirm,
  onResetPassword,
  onResetConfirm,
  onRole,
  onClose,
  onRun,
}: {
  action: AccountAction
  roles: AccountRoleOption[]
  sessions: AccountSession[]
  busy: string
  pending: PendingOperation | null
  reauthenticated: boolean
  lastOwner: boolean
  resetPassword: string
  resetConfirm: string
  onResetPassword: (value: string) => void
  onResetConfirm: (value: string) => void
  onRole: (role: AccountRole) => void
  onClose: () => void
  onRun: (operation: PendingOperation, password?: string) => void
}) {
  const account = action.account
  const blocked = busy !== '' || Boolean(pending && !reauthenticated)
  const [confirmation, setConfirmation] = useState<PendingOperation | null>(null)
  useEffect(() => setConfirmation(null), [account.id, action.type])

  if (action.type === 'sessions') {
    return <div className="account-action">
      <h4 className="account-action-title">Sessions for {account.username}</h4>
      {sessions.length === 0 ? <p className="account-empty">No active sessions.</p> : <div className="account-list">
        {sessions.map((item) => <div className="account-list-row" key={item.id}>
          <div>
            <div className="account-row-title">{item.peer_address || 'Unknown peer'}{item.current && <span className="account-you">Current</span>}</div>
            <div className="account-row-detail">Last active <Age seconds={item.last_seen_at} /> · expires {dateTime(item.expires_at)}</div>
          </div>
          <Button disabled={busy !== '' || Boolean(pending)} onClick={() => setConfirmation({ type: 'revoke-session', accountID: account.id, username: account.username, sessionID: item.id, peer: item.peer_address || 'unknown session' })}>
            Revoke {item.current ? 'current session' : item.peer_address || 'session'}
          </Button>
        </div>)}
        <div className="account-list-row">
          <span>End every active session for <strong>{account.username}</strong>.</span>
          <Button disabled={busy !== '' || Boolean(pending)} onClick={() => setConfirmation({ type: 'revoke-sessions', accountID: account.id, username: account.username })}>
            Revoke all for “{account.username}”
          </Button>
        </div>
      </div>}
      {confirmation && <Notice
        tone="critical"
        component="Session revocation"
        summary={`${operationLabel(confirmation)}?`}
        details="Revocation is immediate and cannot be undone. Account credentials are unchanged."
        defaultOpen
        actions={<>
          <Button disabled={busy !== '' || Boolean(pending)} onClick={() => {
            const operation = confirmation
            setConfirmation(null)
            onRun(operation)
          }}>{operationLabel(confirmation)}</Button>
          <Button disabled={busy !== ''} onClick={() => setConfirmation(null)}>Keep sessions</Button>
        </>}
      />}
      <div className="account-actions"><Button disabled={busy !== '' || Boolean(pending)} onClick={onClose}>Close sessions</Button></div>
    </div>
  }

  if (action.type === 'password') {
    const retry = pending?.type === 'password' && reauthenticated
    return <form className="account-form account-action" onSubmit={(event) => {
      event.preventDefault()
      if (resetPassword !== resetConfirm) return
      onRun({ type: 'password', accountID: account.id, username: account.username }, resetPassword)
    }}>
      <h4 className="account-action-title">Reset password for {account.username}</h4>
      <Field label="New password" type="password" value={resetPassword} autoComplete="new-password" minLength={12} disabled={blocked} required onChange={(event) => onResetPassword(event.target.value)} />
      <Field label="Repeat new password" type="password" value={resetConfirm} autoComplete="new-password" minLength={12} disabled={blocked} required onChange={(event) => onResetConfirm(event.target.value)} />
      {resetPassword !== resetConfirm && resetConfirm && <div role="alert" className="account-inline-error">The two passwords do not match.</div>}
      <div className="account-actions">
        <Button type="submit" kind="primary" disabled={blocked || !resetPassword || resetPassword !== resetConfirm}>
          {busy === 'password' ? 'Resetting…' : retry ? `Retry reset for “${account.username}”` : `Reset password for “${account.username}”`}
        </Button>
        <Button disabled={busy !== ''} onClick={onClose}>Close</Button>
      </div>
    </form>
  }

  const operation: PendingOperation = action.type === 'role'
    ? { type: 'role', accountID: account.id, username: account.username, role: action.role }
    : action.type === 'enabled'
      ? { type: 'enabled', accountID: account.id, username: account.username, enabled: !account.enabled }
      : { type: 'delete', accountID: account.id, username: account.username }
  const demotesLastOwner = action.type === 'role' && lastOwner && action.role !== 'owner'

  return <Notice
    tone={action.type === 'role' ? 'warning' : 'critical'}
    component="Account change"
    summary={action.type === 'role'
      ? `Change the role for “${account.username}”?`
      : action.type === 'enabled'
        ? `${account.enabled ? 'Disable' : 'Enable'} “${account.username}”?`
        : `Delete “${account.username}”?`}
    details={action.type === 'role' ? <RolePicker label="New role" roles={roles} value={action.role} disabled={blocked} onChange={onRole} />
      : action.type === 'enabled' ? (account.enabled
        ? 'Disabling an account immediately prevents new sign-ins and ends its sessions.'
        : 'Enabling the account permits sign-in again. Its password is unchanged.')
        : 'Deletion ends every session and removes the account. This cannot be undone.'}
    defaultOpen
    actions={<>
      <Button disabled={blocked || action.type === 'role' && action.role === account.role || demotesLastOwner} onClick={() => onRun(operation)}>
        {busy ? 'Working…' : `${pending && reauthenticated ? 'Retry ' : ''}${operationLabel(operation)}`}
      </Button>
      <Button disabled={busy !== ''} onClick={onClose}>Keep “{account.username}” unchanged</Button>
    </>}
  />
}

function RolePicker({
  label,
  roles,
  value,
  disabled,
  onChange,
}: {
  label: string
  roles: AccountRoleOption[]
  value: AccountRole
  disabled: boolean
  onChange: (role: AccountRole) => void
}) {
  const id = useId()
  return <div className="account-picker">
    <label htmlFor={id}>{label}</label>
    <select id={id} aria-describedby={`${id}-description`} value={value} disabled={disabled} onChange={(event) => onChange(event.target.value as AccountRole)}>
      {roles.map((role) => <option key={role.value} value={role.value}>{role.label}</option>)}
    </select>
    <small id={`${id}-description`}>{roles.find((role) => role.value === value)?.description}</small>
  </div>
}
