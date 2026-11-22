import { useEffect, useRef, useState } from 'react'
import type { ComponentProps, FormEvent } from 'react'
import { api } from '../lib/api'
import type { AlertChannel, AlertChannelInput, AlertChannelKind, PrivateNtfy } from '../lib/alerts'
import { Button, Field } from '../components/ui'
import { PropList, PropRow } from '../components/PropertyPanel'
import { dateTime, decimal } from '../lib/format'
import { StateLine } from './InsightsState'

/** The server's bound (alerts.MaxChannels): channels beside the webhook. */
export const MAX_CHANNELS = 4
export const KIND_WORD: Record<AlertChannelKind, string> = { ntfy: 'ntfy', telegram: 'Telegram' }

const when = (value: number | null) => value == null ? 'Not yet' : dateTime(value)
const errorText = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)

/** What a channel sends and who can read it. Shown with every channel and in its form, whether on or off. The facts
 *  are the ones the controller's ntfy and Telegram notices carry (alerts.noticeText). */
export function channelDisclosure(kind: AlertChannelKind, host: string): string {
  const facts = 'each incident\'s number, rule name, condition, urgency, category and start and recovery times, with the device name and measured value when the incident has them,'
  return kind === 'telegram'
    ? `When automatic alerts are on, this channel sends ${facts} to Telegram (api.telegram.org) for the chat you set. Telegram and everyone in that chat can read them.`
    : `When automatic alerts are on, this channel sends ${facts} to the ntfy server${host ? ` at ${host}` : ' you set'}, under your topic. The server's operator and anyone who can read that topic can read them.`
}

/** The host of a typed ntfy URL, once it is one the server could accept the shape of; '' until then. */
function typedHost(raw: string): string {
  try {
    const url = new URL(raw)
    return url.protocol === 'https:' ? url.hostname.replace(/^\[|\]$/g, '').replace(/\.$/, '').toLowerCase() : ''
  } catch { return '' }
}

interface Draft {
  id: number | null; kind: AlertChannelKind; name: string; enabled: boolean
  serverURL: string; topic: string; token: string; chatID: string; clearToken: boolean
}
const blank = (kind: AlertChannelKind): Draft =>
  ({ id: null, kind, name: '', enabled: true, serverURL: '', topic: '', token: '', chatID: '', clearToken: false })

/** Only the fields typed are sent: a blank secret keeps the stored one. Kind is fixed once a channel exists. */
function requestOf(draft: Draft): AlertChannelInput {
  const input: AlertChannelInput = { kind: draft.kind, name: draft.name, enabled: draft.enabled }
  if (draft.kind === 'ntfy') {
    if (draft.serverURL) input.server_url = draft.serverURL
    if (draft.topic) input.topic = draft.topic
    if (draft.clearToken) input.token = ''
    else if (draft.token) input.token = draft.token
  } else {
    if (draft.token) input.token = draft.token
    if (draft.chatID) input.chat_id = draft.chatID
  }
  return input
}

/** A field with a line under it that stays (a placeholder disappears as you type), announced with the field. */
function HintedField({ hint, id, ...props }: { hint: string; id: string } & ComponentProps<typeof Field>) {
  return <div className="alerts-field">
    <Field {...props} aria-describedby={id} />
    <p id={id} className="alerts-hint">{hint}</p>
  </div>
}

/** One explicit test's progress and outcome, kept per channel so a slow test holds up no other card. `revision` is
 * the destination it was sent to: once a refresh shows another, from any session, the result is not shown. */
interface TestState { pending: boolean; error: string; notice: string; revision: string }

/**
 * Alerts → Delivery, below the webhook: the ntfy and Telegram channels, each with its own outbox, and the owner's
 * private-ntfy setting (D24). Saving a channel sends nothing; Send test is the only write that reaches a destination.
 */
export function AlertChannels({ channels, privateNtfy, owner, onChannel, onRemoved, onPrivateNtfy }: {
  channels: AlertChannel[]
  privateNtfy: PrivateNtfy
  owner: boolean
  /** A channel the controller saved. */
  onChannel: (channel: AlertChannel) => void
  onRemoved: (id: number) => void
  onPrivateNtfy: (setting: PrivateNtfy) => void
}) {
  const [draft, setDraft] = useState<Draft | null>(null)
  const [busy, setBusy] = useState(false)
  // Each outcome is said beside the control that caused it: `form` under the channel form's buttons, `channel-<id>`
  // in that channel's card (a save, or the removal of the card above it), `list` when no card is left to hold it,
  // `private` and `private-form` in the private-ntfy section. Tests keep their own, per channel.
  const [outcome, setOutcome] = useState<{ place: string; error: string; notice: string } | null>(null)
  const [tests, setTests] = useState<Record<number, TestState>>({})
  // Each channel's saved configuration, counted up on every save: a test answer from before a save is about the old
  // destination, so it is dropped rather than shown beside the new one.
  const testGeneration = useRef<Record<number, number>>({})
  const [confirmRemove, setConfirmRemove] = useState<number | null>(null)
  // The private-ntfy value the open confirmation asks for, fixed when it opens (null while closed): a refresh that
  // shows another session's change never turns a confirmation to block into one to allow.
  const [privateTarget, setPrivateTarget] = useState<boolean | null>(null)
  const [password, setPassword] = useState('')
  const privateWriting = useRef(false)
  const privateForm = useRef<HTMLFormElement>(null)
  // The control to focus once a change has re-rendered: the opened form's heading, the card a form closed back to,
  // the notice a removal left, or the private-ntfy control. The pressed control is often gone or disabled. The
  // effects that close a form on refresh come after this one, so the notice they ask for is focused once rendered.
  const focusNext = useRef<string | null>(null)
  useEffect(() => {
    const key = focusNext.current
    if (!key || busy) return
    focusNext.current = null
    document.querySelector<HTMLElement>(`[data-focus="${key}"]`)?.focus()
  })
  // Once the setting already is what the confirmation asks for (another session changed it), there is nothing to
  // confirm: the form closes without a write and says so. Focus inside the closing form moves to that notice.
  useEffect(() => {
    if (privateTarget == null || privateWriting.current || privateNtfy.allowed !== privateTarget) return
    if (privateForm.current?.contains(document.activeElement)) focusNext.current = 'channel-notice-private'
    setPrivateTarget(null); setPassword('')
    setOutcome({ place: 'private', error: '', notice: `Private ntfy servers were already ${privateTarget ? 'allowed' : 'blocked'} from another session. Nothing was changed.` })
  }, [privateNtfy.allowed, privateTarget])
  // A refresh that no longer lists the channel being edited (another session removed it) closes its editor, which
  // would otherwise keep every other card's controls disabled with no Cancel left to press, and says why. The
  // editor sat in the removed card, so it is already gone: focus it held has fallen to the page body, and moves to
  // the notice; focus elsewhere stays where the reader left it.
  const editedName = useRef('')
  useEffect(() => {
    if (draft?.id == null || busy || channels.some((channel) => channel.id === draft.id)) return
    if (document.activeElement == null || document.activeElement === document.body) focusNext.current = 'channel-notice-list'
    setDraft(null)
    setOutcome({ place: 'list', error: '', notice: `"${editedName.current}" was removed in another session. Nothing was saved.` })
  }, [channels, draft?.id, busy])

  async function act(place: string, action: () => Promise<{ place: string; notice: string }>) {
    setBusy(true); setOutcome(null)
    try { setOutcome({ error: '', ...await action() }); return true }
    catch (cause) { setOutcome({ place, error: errorText(cause), notice: '' }); return false }
    finally { setBusy(false) }
  }
  const said = (place: string) => outcome?.place === place && <>
    {outcome.error && <StateLine tone="critical">{outcome.error}</StateLine>}
    {outcome.notice && <p className="alerts-notice" role="status" tabIndex={-1} data-focus={`channel-notice-${place}`}>{outcome.notice}</p>}
  </>
  function open(next: Draft) {
    setDraft(next); setOutcome(null); setConfirmRemove(null)
    editedName.current = next.name
    focusNext.current = 'channel-form-heading'
  }
  function close(back: number | null) {
    setDraft(null)
    focusNext.current = back == null ? 'channel-add' : `channel-edit-${back}`
  }
  async function save(event: FormEvent) {
    event.preventDefault()
    if (!draft) return
    const current = draft
    // A refusal is said under the form's buttons and keeps every field, the typed token included, so a corrected
    // retry still carries the replacement. A saved channel closes the form; its notice goes to its card.
    let saved: number | null = null
    const ok = await act('form', async () => {
      const channel = await api.saveAlertChannel(current.id, requestOf(current))
      onChannel(channel)
      saved = channel.id
      // A test result is about the destination it reached; after a save it may no longer be this channel's.
      testGeneration.current[channel.id] = (testGeneration.current[channel.id] ?? 0) + 1
      setTests((all) => { const next = { ...all }; delete next[channel.id]; return next })
      return { place: `channel-${channel.id}`, notice: `Channel "${channel.name}" saved. Nothing was sent; use Send test to check it.` }
    })
    if (ok) close(saved)
  }
  async function test(channel: AlertChannel) {
    const generation = testGeneration.current[channel.id] ?? 0
    const revision = channel.revision
    setTests((all) => ({ ...all, [channel.id]: { pending: true, error: '', notice: '', revision } }))
    let result: TestState
    try {
      const answer = await api.testAlertChannel(channel.id)
      result = answer.sent
        ? { pending: false, error: '', notice: `Test sent to "${channel.name}". Check that it arrived.`, revision }
        : { pending: false, error: `Test not sent to "${channel.name}": ${answer.error}`, notice: '', revision }
    } catch (cause) {
      result = { pending: false, error: `Test not sent to "${channel.name}": ${errorText(cause)}`, notice: '', revision }
    }
    if ((testGeneration.current[channel.id] ?? 0) !== generation) return
    setTests((all) => ({ ...all, [channel.id]: result }))
  }
  async function remove(channel: AlertChannel) {
    const index = channels.findIndex((item) => item.id === channel.id)
    const neighbour = channels[index + 1] ?? channels[index - 1]
    const place = neighbour ? `channel-${neighbour.id}` : 'list'
    const ok = await act(`channel-${channel.id}`, async () => {
      await api.deleteAlertChannel(channel.id)
      onRemoved(channel.id)
      return { place, notice: `Channel "${channel.name}" removed. Its queued notices were dropped.` }
    })
    if (ok) { setConfirmRemove(null); focusNext.current = `channel-notice-${place}` }
    else focusNext.current = `channel-confirm-remove-${channel.id}`
  }
  async function setPrivate(event: FormEvent) {
    event.preventDefault()
    if (privateTarget == null) return
    const allowed = privateTarget
    privateWriting.current = true
    const ok = await act('private-form', async () => {
      await api.reauthenticate(password)
      const { changed, ...setting } = await api.setPrivateNtfy(allowed)
      onPrivateNtfy(setting)
      if (!changed) {
        return { place: 'private', notice: `Private ntfy servers were already ${allowed ? 'allowed' : 'blocked'} from another session. Nothing was changed.` }
      }
      return { place: 'private', notice: allowed ? 'Private ntfy servers are allowed. The change was recorded in the audit log.'
        : 'Private ntfy servers are blocked again. The change was recorded in the audit log.' }
    })
    privateWriting.current = false
    setPassword('')
    if (ok) { setPrivateTarget(null); focusNext.current = 'channel-private-toggle' }
    else focusNext.current = 'channel-private-password'
  }

  const editing = draft != null
  const existing = draft?.id != null ? channels.find((channel) => channel.id === draft.id) : undefined
  const update = (change: Partial<Draft>) => setDraft((current) => current && { ...current, ...change })

  const form = draft && (() => {
    // The disclosure names the server the channel will send to: the typed URL's host once it is one, the stored
    // host while the replacement is blank, and no host while a typed URL is still incomplete.
    const typed = typedHost(draft.serverURL)
    const host = draft.kind !== 'ntfy' ? '' : draft.serverURL ? typed : existing?.host ?? ''
    // A replacement URL may name another server on the same host (another port or path), so any typed replacement,
    // not only a new host, carries the warning that a kept token goes with it.
    const tokenMoves = existing != null && draft.kind === 'ntfy' && draft.serverURL !== '' && !draft.token && !draft.clearToken
    const keep = (what: string) => existing ? `Leave blank to keep ${what}. ` : ''
    return <form onSubmit={(event) => void save(event)} aria-labelledby="alerts-channel-form-heading" className="alerts-channel-form">
      <h3 id="alerts-channel-form-heading" className="alerts-heading" tabIndex={-1} data-focus="channel-form-heading">{existing ? `Edit ${existing.name}` : 'Add a channel'}</h3>
      <fieldset className="alerts-fields" disabled={busy}>
        {draft.id == null && <label>Channel type<select value={draft.kind} onChange={(event) => setDraft({ ...blank(event.target.value as AlertChannelKind), name: draft.name, enabled: draft.enabled })}>
          <option value="ntfy">ntfy</option><option value="telegram">Telegram</option>
        </select></label>}
        <Field label="Channel name" value={draft.name} required maxLength={40} autoComplete="off" onChange={(event) => update({ name: event.target.value })} />
        {draft.kind === 'ntfy' ? <>
          <HintedField id="alerts-channel-url-hint" label={existing ? 'Replace server URL (optional)' : 'ntfy server URL'} type="url" required={!existing} value={draft.serverURL}
            placeholder={existing ? undefined : 'https://ntfy.sh'} autoComplete="off" onChange={(event) => update({ serverURL: event.target.value })}
            hint={`${keep(existing?.host || 'the stored server')}The server alone, such as https://ntfy.sh or your own server's address; the topic goes in its own field.`} />
          <HintedField id="alerts-channel-topic-hint" label={existing ? 'Replace topic (optional)' : 'Topic'} required={!existing} value={draft.topic} autoComplete="off"
            onChange={(event) => update({ topic: event.target.value })}
            hint={`${keep('the stored topic')}1–64 letters, digits, - or _. Anyone who knows a public topic's name can read it, so choose one that is hard to guess.`} />
          <HintedField id="alerts-channel-token-hint" label={existing ? 'Replace access token (optional)' : 'Access token (optional)'} type="password" value={draft.token}
            autoComplete="new-password" onChange={(event) => update({ token: event.target.value, clearToken: false })}
            hint={tokenMoves ? `A stored access token, if this channel has one, will be sent to ${typed ? `the server at ${typed}` : 'the new server URL'}. Type a new one, or remove the stored one below, if that server should not get it.`
              : `${keep('the stored token, if any')}Only if your server or topic needs one.`} />
        </> : <>
          <HintedField id="alerts-channel-bot-hint" label={existing ? 'Replace bot token (optional)' : 'Bot token'} type="password" required={!existing} value={draft.token}
            autoComplete="new-password" onChange={(event) => update({ token: event.target.value })}
            hint={`${keep('the stored token')}From BotFather in Telegram (/newbot), shaped like 123456789:ABC…`} />
          <HintedField id="alerts-channel-chat-hint" label={existing ? 'Replace chat ID (optional)' : 'Chat ID'} required={!existing} value={draft.chatID} autoComplete="off"
            onChange={(event) => update({ chatID: event.target.value })}
            hint={`${keep('the stored chat ID')}A number such as -1001234567890, or @channelname for a public channel. The bot can write to a person only after they message it, and to a group only after it is added.`} />
        </>}
      </fieldset>
      {existing && draft.kind === 'ntfy' && <label className="alerts-checkbox"><input type="checkbox" checked={draft.clearToken} disabled={busy} onChange={(event) => update({ clearToken: event.target.checked, token: '' })} />Remove the stored access token</label>}
      <label className="alerts-checkbox"><input type="checkbox" checked={draft.enabled} disabled={busy} onChange={(event) => update({ enabled: event.target.checked })} />Send automatic alerts to this channel</label>
      <p className="alerts-text">{channelDisclosure(draft.kind, host)}</p>
      <p className="alerts-text">{draft.kind === 'ntfy'
        ? `HTTPS only; redirects are not followed. ${privateNtfy.allowed ? 'Servers at private addresses are allowed (see Private ntfy servers below).' : 'Servers at private addresses and .local names are refused while Private ntfy servers is blocked.'}`
        : 'Sends only to api.telegram.org over HTTPS; redirects are not followed.'}
        {' '}The destination and token are encrypted by the controller keyring and never shown again. Saving sends nothing{existing ? ' and drops this channel\'s waiting notices' : ''}.</p>
      <div className="alerts-actions">
        <Button type="submit" kind="primary" disabled={busy}>Save channel</Button>
        <Button disabled={busy} onClick={() => close(draft.id)}>Cancel</Button>
      </div>
      {said('form')}
    </form>
  })()

  return <>
    <section className="alerts-section alerts-delivery" aria-labelledby="alerts-channels-heading">
      <h2 id="alerts-channels-heading" className="alerts-heading">ntfy and Telegram channels</h2>
      <p className="alerts-text">Each channel has its own queue, so a channel that is down or slow never delays the webhook or another channel. A notice that cannot be delivered gets up to three attempts in total, five minutes apart, and is dropped after 30 minutes. Each channel holds at most 50 waiting notices; the webhook holds 100.</p>
      {owner && channels.length > 0 && <p className="alerts-text">Send test sends one test notification now, even when automatic alerts are off. It is never queued or retried, and carries no incident details.</p>}
      {channels.length === 0 && <p className="alerts-text">No channels yet.</p>}
      {channels.map((channel) => {
        const testing = tests[channel.id]?.revision === channel.revision ? tests[channel.id] : undefined
        const editingThis = draft?.id === channel.id
        return <article key={channel.id} className="alerts-channel" aria-labelledby={`alerts-channel-${channel.id}`}>
          <h3 id={`alerts-channel-${channel.id}`} className="alerts-heading">{channel.name} <span className="alerts-reason">· {KIND_WORD[channel.kind] ?? channel.kind}</span></h3>
          <PropList>
            <PropRow label="Destination">{channel.host || 'Unavailable'}</PropRow>
            <PropRow label="Automatic alerts">{channel.enabled ? 'On' : 'Off'}</PropRow>
            <PropRow label="Waiting to send">{channel.queued === 0 ? 'None' : `${decimal(channel.queued)} ${channel.queued === 1 ? 'notice' : 'notices'}`}</PropRow>
            <PropRow label="Last alert attempt">{when(channel.last_attempt_at)}</PropRow>
            <PropRow label="Last successful alert">{when(channel.last_success_at)}</PropRow>
          </PropList>
          {channel.last_error && <StateLine tone="warning">This channel needs attention: {channel.last_error}</StateLine>}
          <p className="alerts-text">{channelDisclosure(channel.kind, channel.host)}</p>
          {owner && <div className="alerts-actions">
            <Button disabled={busy || editing} data-focus={`channel-edit-${channel.id}`}
              onClick={() => open({ ...blank(channel.kind), id: channel.id, name: channel.name, enabled: channel.enabled })}>Edit {channel.name}</Button>
            {/* Pending, the button stays focusable (aria-disabled, guarded here): disabling it would drop focus. */}
            <Button disabled={busy || editingThis} aria-disabled={testing?.pending || undefined}
              onClick={() => { if (!testing?.pending) void test(channel) }}>Send test to {channel.name}</Button>
            {confirmRemove === channel.id
              ? <span className="alerts-confirm" role="group" aria-labelledby={`alerts-remove-${channel.id}`}><span id={`alerts-remove-${channel.id}`}>Remove {channel.name}? {channel.queued > 0
                ? `Its ${decimal(channel.queued)} waiting ${channel.queued === 1 ? 'notice is' : 'notices are'} dropped, and`
                : 'Its'} delivery results are removed from every incident.</span>
                <Button disabled={busy} data-focus={`channel-confirm-remove-${channel.id}`} onClick={() => void remove(channel)}>Confirm removal</Button>
                <Button disabled={busy} onClick={() => { setConfirmRemove(null); focusNext.current = `channel-remove-${channel.id}` }}>Cancel</Button></span>
              : <Button disabled={busy || editing} data-focus={`channel-remove-${channel.id}`}
                onClick={() => { setConfirmRemove(channel.id); setOutcome(null); focusNext.current = `channel-confirm-remove-${channel.id}` }}>Remove {channel.name}</Button>}
          </div>}
          {testing?.pending && <p className="alerts-notice" role="status">Sending test to &quot;{channel.name}&quot;…</p>}
          {testing?.error && <StateLine tone="critical">{testing.error}</StateLine>}
          {testing?.notice && <p className="alerts-notice" role="status">{testing.notice}</p>}
          {said(`channel-${channel.id}`)}
          {editingThis && form}
        </article>
      })}
      {said('list')}
      {!owner && channels.length > 0 && <p className="alerts-note">Only the controller owner can change or test channels.</p>}
      {owner && !editing && (channels.length < MAX_CHANNELS
        ? <div className="alerts-actions"><Button kind="primary" disabled={busy} data-focus="channel-add" onClick={() => open(blank('ntfy'))}>Add a channel</Button></div>
        : <p className="alerts-note">{MAX_CHANNELS} channels is the most the controller keeps. Remove one to add another.</p>)}
      {owner && draft?.id == null && form}
    </section>
    <section className="alerts-section alerts-delivery" aria-labelledby="alerts-private-ntfy-heading">
      <h2 id="alerts-private-ntfy-heading" className="alerts-heading">Private ntfy servers</h2>
      <p className="alerts-text">Blocked by default. Allowing private servers lets ntfy send alerts to devices on your LAN, including .local names. The webhook and Telegram stay public-only.</p>
      <PropList>
        <PropRow label="Setting">{privateNtfy.allowed ? 'Allowed' : 'Blocked (default)'}</PropRow>
        {privateNtfy.changed_at != null && <PropRow label="Last changed">{`${dateTime(privateNtfy.changed_at)}${privateNtfy.changed_by ? ` by ${privateNtfy.changed_by}` : ''}`}</PropRow>}
      </PropList>
      {said('private')}
      <p className="alerts-text">Allowing it opens a path from the controller to devices on your own network: anyone who can change the server&apos;s name or DNS answers there could point alerts at another device. Every change needs your controller password and is recorded in the audit log with the account that made it.</p>
      <p className="alerts-text">Opened to ntfy while allowed: 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, IPv6 fc00::/7 and .local names. Always blocked: loopback, link-local (including cloud metadata addresses), shared (100.64.0.0/10) and reserved addresses.</p>
      {owner && privateTarget == null && <div className="alerts-actions"><Button disabled={busy} data-focus="channel-private-toggle"
        onClick={() => { setPrivateTarget(!privateNtfy.allowed); setOutcome(null); focusNext.current = 'channel-private-password' }}>
        {privateNtfy.allowed ? 'Block private ntfy servers' : 'Allow private ntfy servers'}
      </Button></div>}
      {owner && privateTarget != null && <form ref={privateForm} onSubmit={(event) => void setPrivate(event)}>
        <p className="alerts-text">{privateTarget
          ? 'Allowing private ntfy servers needs your controller password.'
          : 'Blocking again stops sends to any ntfy channel whose server is at a private address; those channels show a delivery error until you change them.'}</p>
        <fieldset className="alerts-fields alerts-fields-panel" disabled={busy}>
          <Field label="Your controller password" type="password" required value={password} autoComplete="current-password" data-focus="channel-private-password"
            onChange={(event) => setPassword(event.target.value)} />
        </fieldset>
        <div className="alerts-actions">
          <Button type="submit" kind="primary" disabled={busy}>{privateTarget ? 'Confirm: allow private ntfy servers' : 'Confirm: block private ntfy servers'}</Button>
          <Button disabled={busy} onClick={() => { setPrivateTarget(null); setPassword(''); focusNext.current = 'channel-private-toggle' }}>Cancel</Button>
        </div>
        {said('private-form')}
      </form>}
    </section>
  </>
}
