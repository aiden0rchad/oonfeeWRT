import { useCallback, useContext, useEffect, useId, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import type { APIToken, APITokenCreated, APITokenRole, APITokensResponse, MCPAccess } from '../lib/api'
import { Age } from '../components/Quantity'
import { DataGrid } from '../components/DataGrid'
import type { Column } from '../components/DataGrid'
import { PanelHostContext, PanelSection, PropertyPanel, PropList, PropRow, usePanelMode } from '../components/PropertyPanel'
import { Group, Why } from '../components/SettingsParts'
import { calendarDay, dateTime } from '../lib/format'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { Banner, Button, Field, Notice, Status } from '../components/ui'
import './Accounts.css'

type PendingOperation =
  | { type: 'create'; name: string; role: APITokenRole; days: number; assistant: boolean }
  | { type: 'revoke'; id: number; name: string }

const ROLES: { value: APITokenRole; label: string; description: string }[] = [
  { value: 'viewer', label: 'Read only', description: 'Reads controller state. Cannot change anything.' },
  { value: 'operator', label: 'Operator', description: 'Also runs RF scans, on-air checks and speed tests.' },
  { value: 'admin', label: 'Administrator', description: 'Also edits the site, adopts devices and applies changes to routers.' },
]

const EXPIRY_DAYS = [7, 30, 90, 365]

function operationLabel(operation: PendingOperation) {
  return operation.type === 'create' ? `create “${operation.name}”` : `revoke “${operation.name}”`
}

function expired(token: APIToken) {
  return token.expires_at * 1000 <= Date.now()
}

/** An assistant token's role is fixed at read only; the label says what it is for as well. */
function tokenRoleLabel(token: APIToken) {
  return token.assistant ? 'Assistant · read only' : token.role_label
}

/** What Settings hands its section list while the secret shows: `leave` switches section once the owner lets go of it. */
export type LeaveGuard = (leave: () => void) => void

/**
 * Settings, API tokens (owner only): credentials for scripts and integrations. A new token is read only unless the
 * owner raises it; the secret is shown once, in the response that created it, and the controller keeps only a digest.
 * Creating and revoking keep the step-up password confirmation the controller asks for (HTTP 428).
 *
 * Assistant access (D29) sits above the list: the owner's on/off setting for the read-only MCP endpoint, with the
 * controller's own words for what an assistant can read, and assistant tokens are created from the same form.
 */
export function Tokens({ onLeaveGuard }: { onLeaveGuard?: (guard: LeaveGuard | null) => void } = {}) {
  const mode = usePanelMode()
  const [listing, setListing] = useState<APITokensResponse | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busy, setBusy] = useState('')
  // A token's id, 'new' for the create form, or null.
  const [open, setOpen] = useState<number | 'new' | null>(null)
  const [name, setName] = useState('')
  const [role, setRole] = useState<APITokenRole>('viewer')
  const [days, setDays] = useState(90)
  const [assistant, setAssistant] = useState(false)
  // The assistant access setting, the change being confirmed (null when none), and its own messages.
  const [mcp, setMCP] = useState<MCPAccess | null>(null)
  const [mcpError, setMCPError] = useState('')
  const [mcpTarget, setMCPTarget] = useState<boolean | null>(null)
  const [mcpPassword, setMCPPassword] = useState('')
  const [mcpNotice, setMCPNotice] = useState('')
  const mcpConsequence = useId()
  // Whether the latest token-list request failed: a list kept from before is not a count to promise anything on.
  const [listFailed, setListFailed] = useState(false)
  const [created, setCreated] = useState<APITokenCreated | null>(null)
  // 'copied', 'blocked' (the browser refused the clipboard) or ''.
  const [copy, setCopy] = useState<'' | 'copied' | 'blocked'>('')
  // Dropping the one-time secret asks first; `then` is what asked for it (a fresh draft, another section).
  const [discard, setDiscard] = useState<{ then?: () => void } | null>(null)
  const keepButton = useRef<HTMLButtonElement>(null)
  const retryButton = useRef<HTMLButtonElement>(null)
  const reauthField = useRef<HTMLInputElement>(null)
  const secretField = useRef<HTMLInputElement>(null)
  const secretHeading = useRef<HTMLSpanElement>(null)
  const mcpToggle = useRef<HTMLButtonElement>(null)
  const mcpPasswordField = useRef<HTMLInputElement>(null)
  // Where the keyboard goes once the assistant access form has re-rendered: back to the toggle, or the password.
  const mcpFocusNext = useRef<'toggle' | 'password' | null>(null)
  const [confirmRevoke, setConfirmRevoke] = useState(false)
  const [pending, setPending] = useState<PendingOperation | null>(null)
  const [reauthenticated, setReauthenticated] = useState(false)
  const [reauthPassword, setReauthPassword] = useState('')
  const noop = useCallback(() => {}, [])
  const { setHeld } = useContext(PanelHostContext)
  const leaveGuard = useRef(onLeaveGuard)
  leaveGuard.current = onLeaveGuard
  // Advances when the next token expires, so an idle list turns it Expired when its time comes.
  const [clock, setClock] = useState(0)

  const refresh = useCallback(async () => {
    const [tokens, access] = await Promise.allSettled([api.apiTokens(), api.mcpAccess()])
    if (tokens.status === 'fulfilled') {
      setListing(tokens.value)
      setListFailed(false)
      setError('')
    } else {
      setListFailed(true)
      setError(tokens.reason instanceof Error ? tokens.reason.message : String(tokens.reason))
    }
    if (access.status === 'fulfilled') {
      setMCP(access.value)
      setMCPError('')
    } else {
      setMCPError(access.reason instanceof Error ? access.reason.message : String(access.reason))
    }
  }, [])

  useEffect(() => {
    void refresh()
  }, [refresh])

  // The create form becomes the secret view: put the keyboard on its heading.
  useEffect(() => {
    if (created) secretHeading.current?.focus()
  }, [created])

  // The secret shows only here: while it does, the shell holds the page (the rail, the top bar, Back and Forward),
  // the Settings section list asks first, and the browser warns before a reload or close.
  useEffect(() => {
    if (!created) return
    setHeld?.(true)
    leaveGuard.current?.((leave) => setDiscard({ then: leave }))
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => {
      setHeld?.(false)
      leaveGuard.current?.(null)
      window.removeEventListener('beforeunload', warn)
    }
  }, [created, setHeld])

  // What asked for the discard runs once the secret is gone, after the hold above is released: a section
  // change goes through the shell's navigation, which refuses while the page is held.
  const afterDiscard = useRef<(() => void) | null>(null)
  useEffect(() => {
    if (created || !afterDiscard.current) return
    const then = afterDiscard.current
    afterDiscard.current = null
    then()
  }, [created])

  useEffect(() => {
    if (discard) keepButton.current?.focus()
  }, [discard])

  // On 428 the keyboard goes to the password; once it is confirmed, to the named retry.
  useEffect(() => {
    if (!pending) return
    if (reauthenticated) retryButton.current?.focus()
    else reauthField.current?.focus()
  }, [pending, reauthenticated])

  useEffect(() => {
    const next = mcpFocusNext.current
    if (!next || busy !== '') return
    mcpFocusNext.current = null
    if (next === 'toggle') mcpToggle.current?.focus()
    else mcpPasswordField.current?.focus()
  })

  useEffect(() => {
    const now = Date.now()
    const next = Math.min(...(listing?.tokens ?? []).map((item) => item.expires_at * 1000).filter((ms) => ms > now))
    if (!Number.isFinite(next)) return
    const timer = window.setTimeout(() => setClock((value) => value + 1), Math.min(next - now + 1000, 2 ** 31 - 1))
    return () => window.clearTimeout(timer)
  }, [listing, clock])

  async function run(operation: PendingOperation) {
    setBusy(operation.type)
    setError('')
    setNotice('')
    try {
      if (operation.type === 'create') {
        setCreated(await api.createAPIToken(operation.name, operation.role, operation.days, operation.assistant))
        setCopy('')
        setDiscard(null)
        setName('')
        setRole('viewer')
        setAssistant(false)
      } else {
        await api.revokeAPIToken(operation.id)
        setConfirmRevoke(false)
        setOpen(null)
        setNotice(`${operationLabel(operation)} completed. Anything using it is refused from now on.`)
      }
      setPending(null)
      setReauthenticated(false)
      await refresh()
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 428) {
        // The amber password prompt says what is needed; red is for errors.
        setPending(operation)
        setReauthenticated(false)
      } else {
        setError(cause instanceof Error ? cause.message : String(cause))
      }
    } finally {
      setBusy('')
    }
  }

  async function reauthenticate(event: React.FormEvent) {
    event.preventDefault()
    setBusy('reauth')
    setError('')
    try {
      await api.reauthenticate(reauthPassword)
      // The reauthentication notice itself now says the action has not run; one message, not two.
      setReauthenticated(true)
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      setReauthPassword('')
      setBusy('')
    }
  }

  /** Turning assistant access on or off: the password first, then the change, as the private ntfy setting does. */
  async function changeAssistantAccess(event: React.FormEvent) {
    event.preventDefault()
    if (mcpTarget == null) return
    const enabled = mcpTarget
    setBusy('mcp')
    setMCPError('')
    setMCPNotice('')
    try {
      await api.reauthenticate(mcpPassword)
      const result = await api.setMCPAccess(enabled)
      setMCP(result)
      setMCPTarget(null)
      mcpFocusNext.current = 'toggle'
      setMCPNotice(!result.changed
        ? `Assistant access was already ${enabled ? 'on' : 'off'}. Nothing was changed.`
        : enabled
          ? 'Assistant access is on. Only assistant tokens are accepted, and the controller records every read an assistant makes.'
          : 'Assistant access is off. The controller no longer answers on /mcp; assistant tokens stay until you revoke them.')
    } catch (cause) {
      setMCPError(cause instanceof Error ? cause.message : String(cause))
      mcpFocusNext.current = 'password'
    } finally {
      setMCPPassword('')
      setBusy('')
    }
  }

  function cancelPending() {
    setPending(null)
    setReauthenticated(false)
    setReauthPassword('')
    setError('')
  }

  /** Closing the panel drops whatever it held. While the one-time secret shows, only the explicit
   *  acknowledgment (or a second, confirmed close) drops it. */
  function closePanel(acknowledged = false) {
    if (busy !== '') return
    if (created && !acknowledged) {
      setDiscard({})
      return
    }
    cancelPending()
    setCreated(null)
    setCopy('')
    setDiscard(null)
    setConfirmRevoke(false)
    setOpen(null)
  }

  /** The confirmed discard: drop the secret, then do what asked for it. */
  function discardSecret() {
    afterDiscard.current = discard?.then ?? null
    closePanel(true)
  }

  /** Opening anything else while the secret shows asks first. */
  function openPanel(next: number | 'new') {
    if (created) {
      setDiscard({ then: () => freshPanel(next) })
      return
    }
    freshPanel(next)
  }

  /** Every open of the create form is a fresh draft: an abandoned role never carries over. */
  function freshPanel(next: number | 'new') {
    setCreated(null)
    setConfirmRevoke(false)
    setNotice('')
    if (next === 'new') {
      setName('')
      setRole('viewer')
      setAssistant(false)
      setDays(listing?.default_days ?? 90)
    }
    setOpen(next)
  }

  async function copySecret(secret: string) {
    try {
      await navigator.clipboard.writeText(secret)
      setCopy('copied')
    } catch {
      // Plain HTTP and some browsers refuse the clipboard: select the whole value for a manual copy.
      setCopy('blocked')
      secretField.current?.focus()
      secretField.current?.select()
    }
  }

  const tokens = listing?.tokens ?? []
  const liveAssistantTokens = tokens.filter((item) => item.assistant && !expired(item)).length
  const countKnown = listing != null && !listFailed
  const token = typeof open === 'number' ? tokens.find((item) => item.id === open) : undefined
  const messages = <>
    {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
    {notice && <div role="status"><Banner tone="accent">{notice}</Banner></div>}
  </>
  const panelOpen = open === 'new' || token !== undefined
  // The named retry lives in one place: the panel footer for a create, the revoke confirmation for a revoke.
  const reauth = pending && <ReauthNotice pending={pending} busy={busy} reauthenticated={reauthenticated}
    reauthPassword={reauthPassword} onPassword={setReauthPassword} onSubmit={reauthenticate}
    onCancel={cancelPending} passwordRef={reauthField} />

  const columns: Column<APIToken>[] = [
    {
      key: 'name',
      header: 'Name',
      width: 200,
      required: true,
      render: (item) => <strong data-token={item.id}>{item.name}</strong>,
      sortBy: (item) => item.name.toLocaleLowerCase(),
    },
    { key: 'role', header: 'Role', width: 170, render: tokenRoleLabel, sortBy: tokenRoleLabel },
    {
      key: 'state',
      header: 'State',
      kind: 'state',
      render: (item) => expired(item) ? <Status value="expired" word="Expired" tone="warning" /> : 'Active',
      sortBy: (item) => expired(item) ? 1 : 0,
    },
    // The panel names the owner; in the Settings column the table is always narrower than 1024 px.
    { key: 'owner', header: 'Created by', priority: 3, render: (item) => item.owner_username, sortBy: (item) => item.owner_username },
    { key: 'expires', header: 'Expires', render: (item) => dateTime(item.expires_at), sortBy: (item) => item.expires_at },
    {
      key: 'used',
      header: 'Last used',
      kind: 'age',
      render: (item) => item.last_used_at ? <Age seconds={item.last_used_at} /> : 'Never',
      sortBy: (item) => item.last_used_at ?? 0,
    },
  ]

  if (!listing && !listFailed && !error) return <div role="status">Loading API tokens…</div>

  return (
    <div className="settings-sections">
      <Group
        title="Assistant access (MCP)"
        anchor="assistant-access"
        description={<>
          Lets an AI assistant read a summary of this network over the Model Context Protocol, with an assistant token.
          Off by default.{' '}
          <Why label="Why? About assistant access" title="What an assistant token can reach">
            An assistant token only reads, and only on <code>/mcp</code>: the REST API refuses it, and <code>/mcp</code>{' '}
            refuses every other token, including read-only script tokens. While this is off, <code>/mcp</code> answers
            like an address the controller does not serve, even a call already under way. Turning it on or off, and
            creating or revoking an assistant token, is recorded in the audit log, and the controller records every read
            an assistant makes.
          </Why>
        </>}
      >
        {mcpError && <div role="alert"><Banner tone="critical">{mcpError}</Banner></div>}
        {!mcp && mcpError && <div className="account-actions">
          <Button disabled={busy !== ''} onClick={() => void refresh()}>Retry</Button>
        </div>}
        {mcpNotice && <div role="status"><Banner tone="accent">{mcpNotice}</Banner></div>}
        {mcp && <>
          <PropList>
            <PropRow label="Setting">{mcp.enabled ? 'On' : 'Off (default)'}</PropRow>
            {mcp.changed_at != null && <PropRow label="Last changed">{`${dateTime(mcp.changed_at)}${mcp.changed_by ? ` by ${mcp.changed_by}` : ''}`}</PropRow>}
            <PropRow label="Address">{mcp.enabled ? <code>{window.location.origin}{mcp.endpoint}</code> : 'MCP address unavailable while access is off'}</PropRow>
            <PropRow label="Assistant tokens">{countKnown ? (liveAssistantTokens > 0 ? `${liveAssistantTokens} unexpired` : 'None found at last check') : <>
              Count unavailable: the token list did not load.{' '}
              <Button disabled={busy !== ''} onClick={() => void refresh()}>Retry</Button>
            </>}</PropRow>
          </PropList>
          <h3 className="account-action-title">What an assistant will see</h3>
          <p className="account-help"><strong>{mcp.disclosure}</strong></p>
          <ul className="mcp-sees">
            {mcp.tools.map((tool) => <li key={tool.name}><strong>{tool.title}:</strong> {tool.sees}</li>)}
          </ul>
          <p className="account-help">{mcp.caveat}</p>
          {mcpTarget == null ? <div className="account-actions">
            <Button ref={mcpToggle} disabled={busy !== '' || Boolean(pending) || Boolean(created)}
              onClick={() => { setMCPTarget(!mcp.enabled); setMCPNotice(''); setMCPError(''); mcpFocusNext.current = 'password' }}>
              {mcp.enabled ? 'Turn assistant access off' : 'Turn assistant access on'}
            </Button>
          </div> : <form className="account-form" onSubmit={(event) => void changeAssistantAccess(event)}>
            <p className="account-help" id={mcpConsequence}>{!mcpTarget
              ? 'Turning assistant access off makes the controller stop answering on /mcp at once. Assistant tokens stay until you revoke them.'
              : !countKnown
                ? 'The token list did not load. Turning this on lets any unexpired assistant token read immediately: check the list before you continue.'
                : 'Turning this on lets any unexpired assistant token read immediately. Review assistant tokens in the list below before you continue.'}</p>
            <Field ref={mcpPasswordField} label="Current password" type="password" value={mcpPassword} autoComplete="current-password" required
              aria-describedby={mcpConsequence}
              disabled={busy !== ''} onChange={(event) => setMCPPassword(event.target.value)} />
            <div className="account-actions">
              <Button type="submit" kind="primary" disabled={busy !== '' || !mcpPassword}>
                {busy === 'mcp' ? 'Saving…' : mcpTarget ? 'Confirm: turn assistant access on' : 'Confirm: turn assistant access off'}
              </Button>
              <Button disabled={busy !== ''} onClick={() => { setMCPTarget(null); setMCPPassword(''); mcpFocusNext.current = 'toggle' }}>Cancel</Button>
            </div>
          </form>}
        </>}
      </Group>

      <Group
        title={countKnown ? `API tokens · ${tokens.length}` : 'API tokens'}
        anchor="tokens-list"
        description={<>
          Credentials for scripts and integrations, and for assistants, sent as <code>Authorization: Bearer</code>.{' '}
          <Why label="Why? About API tokens" title="What a token can reach">
            A token acts with the role chosen here and never above its owner's own role. Anything that asks for your
            password, and account, backup, restore and token administration, refuses every token. Changing, disabling
            or deleting the owner's account, or changing its password, revokes its tokens.
          </Why>
        </>}
        actions={<Button kind="primary" disabled={busy !== '' || Boolean(pending)} onClick={() => openPanel('new')}>Create a token</Button>}
      >
        {!panelOpen && messages}
        <DataGrid
          tableLabel="API tokens"
          noun="tokens"
          rows={tokens}
          rowKey={(item) => String(item.id)}
          columns={columns}
          list={{ state: 'state', facts: [{ header: 'Role, expiry and last use', wide: true, render: (item) => <span className="token-fact">{expired(item)
            ? <>{tokenRoleLabel(item)} · expired {calendarDay(item.expires_at)}</>
            : <>{tokenRoleLabel(item)} · until {calendarDay(item.expires_at)} · {item.last_used_at ? <>used <Age seconds={item.last_used_at} /></> : 'never used'}</>}</span> }] }}
          rowsWrap={(item) => `${item.name}|${tokenRoleLabel(item)}|${item.expires_at}|${item.last_used_at ?? ''}`}
          listWhenCramped
          empty={listFailed ? 'The token list did not load.' : 'No API tokens. Nothing can sign in without a browser session.'}
          emptyAction={listFailed ? <Button disabled={busy !== ''} onClick={() => void refresh()}>Retry</Button> : undefined}
          onRowClick={(item) => { if (busy === '' && !pending && !created && open !== item.id) openPanel(item.id) }}
          panel={{
            key: token ? String(token.id) : null,
            docked: mode === 'docked',
            onFollow: (item) => { if (busy === '' && !pending && !confirmRevoke && !created) openPanel(item.id) },
            onClose: () => closePanel(),
            onOrder: noop,
          }}
        />
      </Group>

      {open === 'new' && (
        <TokenPanelFrame name={created ? created.token.name : 'Create a token'} rowID={created ? created.token.id : null} onClose={() => closePanel()} footer={created
          ? <Button onClick={() => closePanel(true)}>I have stored the token</Button>
          : pending?.type === 'create'
            ? reauthenticated && <Button ref={retryButton} kind="primary" disabled={busy !== ''} onClick={() => void run(pending)}>
              {busy === 'create' ? 'Creating…' : `Retry ${operationLabel(pending)}`}
            </Button>
            : <Button type="submit" form="token-create-form" kind="primary" disabled={busy !== '' || !name.trim() || Boolean(pending)}>
              {busy === 'create' ? 'Creating…' : 'Create token'}
            </Button>
        }>
          {messages}
          {created ? <PanelSection title={<span ref={secretHeading} tabIndex={-1}>Copy the token now</span>}>
            {discard && <Notice
              tone="critical"
              component="Unsaved token"
              summary="Close without storing the token?"
              details="It cannot be shown again. If it is lost, revoke it and create another."
              defaultOpen
              alwaysOpen
              actions={<>
                <Button onClick={discardSecret}>Close and lose the token</Button>
                <Button ref={keepButton} kind="primary" onClick={() => { setDiscard(null); secretHeading.current?.focus() }}>Keep it open</Button>
              </>}
            />}
            <Notice
              tone="warning"
              component="One-time secret"
              summary="This is the only time the controller shows this token."
              details="The controller keeps only a digest of it, so it cannot show it again. If it is lost, revoke it and create another."
              defaultOpen
              alwaysOpen
            />
            <div className="account-form">
              <Field ref={secretField} label="Token" value={created.secret} readOnly spellCheck={false} autoComplete="off"
                aria-describedby="token-copy-status"
                onFocus={(event) => event.currentTarget.select()} style={{ fontFamily: 'var(--font-mono)' }} />
              <div className="account-actions">
                <Button kind="primary" onClick={() => void copySecret(created.secret)}>Copy token</Button>
              </div>
              <p id="token-copy-status" className="account-help" role="status">
                {copy === 'copied' && 'Token copied to the clipboard.'}
                {copy === 'blocked' && 'The browser did not allow copying. The whole token is selected: press Ctrl+C (⌘C on a Mac), or touch and hold it and choose Copy. If you have moved away from it, select the token field again first.'}
              </p>
              {created.token.assistant ? <>
                <p className="account-help">
                  In the assistant&rsquo;s MCP server settings, choose the Streamable HTTP transport, enter this address,
                  and paste the token into its bearer-token field. A client that asks for a header takes the line below.
                  Never paste the token into a conversation. It reads as read only until {dateTime(created.token.expires_at)},
                  and only while assistant access is on{mcp && !mcp.enabled ? ' (it is off now)' : ''}.
                </p>
                <code className="token-header">{window.location.origin}/mcp</code>
                <code className="token-header">Authorization: Bearer &lt;token&gt;</code>
                {window.location.protocol !== 'https:' && <p className="account-help">
                  This page is on plain HTTP, so the token is accepted only from the controller host itself. An assistant
                  on another machine needs the controller&rsquo;s HTTPS address, for example through a reverse proxy.
                </p>}
              </> : <>
                <p className="account-help">Send it in this header. It acts as {created.token.role_label.toLowerCase()} until {dateTime(created.token.expires_at)}.</p>
                <code className="token-header">Authorization: Bearer &lt;token&gt;</code>
              </>}
            </div>
          </PanelSection> : <>
            {reauth}
            {pending?.type === 'create' ? <PanelSection title="Token to create">
              <PropList>
                <PropRow label="Name">{pending.name}</PropRow>
                <PropRow label="For">{pending.assistant ? 'Assistant' : 'Script or integration'}</PropRow>
                <PropRow label="Role">{ROLES.find((item) => item.value === pending.role)?.label}</PropRow>
                <PropRow label="Expires after">{pending.days} days</PropRow>
              </PropList>
            </PanelSection> : <form
              id="token-create-form"
              className="account-form"
              onSubmit={(event) => {
                event.preventDefault()
                if (!pending) void run({ type: 'create', name: name.trim(), role: assistant ? 'viewer' : role, days, assistant })
              }}
            >
              <Field label="Name" value={name} maxLength={64} autoComplete="off" required
                disabled={busy !== ''} onChange={(event) => setName(event.target.value)} />
              <Picker label="For" value={assistant ? 'assistant' : 'script'} disabled={busy !== ''}
                options={[{ value: 'script', label: 'Script or integration' }, { value: 'assistant', label: 'Assistant' }]}
                description={assistant
                  ? 'For an AI assistant over MCP. Read only, accepted only on /mcp while assistant access is on. The REST API refuses it.'
                  : 'Used with the REST API. Assistant access refuses it.'}
                onChange={(value) => setAssistant(value === 'assistant')} />
              {assistant ? <p className="account-help">Role: read only. An assistant token cannot be raised.</p>
                : <Picker label="Role" value={role} disabled={busy !== ''}
                  options={ROLES.map((item) => ({ value: item.value, label: item.label }))}
                  description={<>{ROLES.find((item) => item.value === role)?.description} A token never acts above your own role.</>}
                  onChange={(value) => setRole(value as APITokenRole)} />}
              <Picker label="Expires after" value={String(days)} disabled={busy !== ''}
                options={EXPIRY_DAYS.filter((value) => value <= (listing?.max_days ?? 365)).map((value) => ({ value: String(value), label: `${value} days` }))}
                description="Every token expires. Create a new one before then."
                onChange={(value) => setDays(Number(value))} />
            </form>}
          </>}
        </TokenPanelFrame>
      )}
      {token && (
        <TokenPanelFrame key={token.id} name={token.name} rowID={token.id} onClose={() => closePanel()}
          meta={<><span>{tokenRoleLabel(token)}</span><span>{expired(token) ? 'Expired' : 'Active'}</span></>}>
          {messages}
          {reauth}
          <PanelSection title="Token">
            <PropList>
              <PropRow label="Role">{tokenRoleLabel(token)}</PropRow>
              <PropRow label="For">{token.assistant ? 'An AI assistant, on /mcp only' : 'Scripts and integrations, on the REST API'}</PropRow>
              <PropRow label="Created by">{token.owner_username}</PropRow>
              <PropRow label="Created">{dateTime(token.created_at)}</PropRow>
              <PropRow label="Expires">{dateTime(token.expires_at)}{expired(token) && ' (expired)'}</PropRow>
              <PropRow label="Last used">{token.last_used_at ? <Age seconds={token.last_used_at} /> : 'Never'}</PropRow>
            </PropList>
          </PanelSection>
          <PanelSection title="Revoke">
            {confirmRevoke || pending?.type === 'revoke' ? <Notice
              tone="critical"
              component="Token revocation"
              summary={`Revoke “${token.name}”?`}
              details={token.assistant
                ? 'Revoking this token is permanent. The assistant loses access immediately. Any MCP request still running is stopped.'
                : 'Revocation is permanent. New requests using this token are rejected at once and requests still running are stopped. A router apply stops before its next router: a router already being written finishes its own confirm or rollback, and routers it already changed keep the change.'}
              defaultOpen
              alwaysOpen
              actions={<>
                <Button ref={pending?.type === 'revoke' ? retryButton : undefined} disabled={busy !== '' || Boolean(pending && !reauthenticated)} onClick={() => void run(pending?.type === 'revoke' ? pending : { type: 'revoke', id: token.id, name: token.name })}>
                  {busy === 'revoke' ? 'Revoking…' : `${pending && reauthenticated ? 'Retry ' : ''}Revoke “${token.name}”`}
                </Button>
                <Button disabled={busy !== ''} onClick={() => { cancelPending(); setConfirmRevoke(false) }}>Keep “{token.name}”</Button>
              </>}
            /> : <div className="account-actions">
              <Button disabled={busy !== '' || Boolean(pending)} onClick={() => setConfirmRevoke(true)}>Revoke</Button>
            </div>}
          </PanelSection>
        </TokenPanelFrame>
      )}
    </div>
  )
}

/** The property panel of one token (or of the create form): reports itself to the top bar and hands focus back to its row. */
function TokenPanelFrame({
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
      : page.querySelector<HTMLElement>(`[data-token="${CSS.escape(String(rowID))}"]`)?.closest<HTMLElement>('tr[data-row]') ?? null
    return focusSubjectRow(page, own, true)
  }, [rowID])
  return (
    <PropertyPanel name={name} meta={meta} onClose={onClose} focusRow={focusRow} footer={footer}>
      {children}
    </PropertyPanel>
  )
}

function ReauthNotice({
  pending, busy, reauthenticated, reauthPassword, onPassword, onSubmit, onCancel, passwordRef,
}: {
  pending: PendingOperation
  busy: string
  reauthenticated: boolean
  reauthPassword: string
  onPassword: (value: string) => void
  onSubmit: (event: React.FormEvent) => void
  onCancel: () => void
  passwordRef: React.Ref<HTMLInputElement>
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
        <Button disabled={busy !== ''} onClick={onCancel}>Cancel action</Button>
      ) : (
        <form className="account-reauth" onSubmit={onSubmit}>
          <Field ref={passwordRef} label="Current password" type="password" value={reauthPassword} autoComplete="current-password"
            disabled={busy !== ''} required onChange={(event) => onPassword(event.target.value)} />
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

function Picker({
  label, value, options, description, disabled, onChange,
}: {
  label: string
  value: string
  options: { value: string; label: string }[]
  description: React.ReactNode
  disabled: boolean
  onChange: (value: string) => void
}) {
  const id = useId()
  return <div className="account-picker">
    <label htmlFor={id}>{label}</label>
    <select id={id} aria-describedby={`${id}-description`} value={value} disabled={disabled} onChange={(event) => onChange(event.target.value)}>
      {options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
    </select>
    <small id={`${id}-description`}>{description}</small>
  </div>
}
