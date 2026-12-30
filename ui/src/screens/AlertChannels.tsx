import { useEffect, useRef, useState } from 'react'
import type { ComponentProps, FormEvent } from 'react'
import { api } from '../lib/api'
import type { AlertChannel, AlertChannelInput, AlertChannelKind, PrivateNtfy, PushRemoval } from '../lib/alerts'
import { browserName, currentSubscription, exclusive, notificationPermission, pushSupport, requestPermission, subscribeBrowser, SubscriptionChanged, unsubscribeBrowser } from '../lib/push'
import type { BrowserSubscription } from '../lib/push'
import { Button, Field } from '../components/ui'
import { PropList, PropRow } from '../components/PropertyPanel'
import { dateTime, decimal } from '../lib/format'
import { StateLine } from './InsightsState'

/** The server's bound (alerts.MaxChannels): ntfy and Telegram channels beside the webhook. */
export const MAX_CHANNELS = 4
/** The server's bound (alerts.MaxPushSubscriptions): browsers that receive push alerts. */
export const MAX_PUSH = 8
export const KIND_WORD: Record<AlertChannelKind, string> = { ntfy: 'ntfy', telegram: 'Telegram', webpush: 'Push' }

const when = (value: number | null) => value == null ? 'Not yet' : dateTime(value)
const errorText = (cause: unknown) => cause instanceof Error ? cause.message : String(cause)
/** A refusal the controller answered, so nothing was stored; a lost answer, a server error or a restart may have
 *  stored the write. */
function refused(cause: unknown): boolean {
  const status = cause instanceof Error && 'status' in cause ? (cause as { status: unknown }).status : undefined
  return typeof status === 'number' && status >= 400 && status < 500 && (cause as Error).message !== 'controller restarted'
}

/** The company that runs a push service, where its host makes that plain; '' when this controller cannot tell. */
export function pushOperator(host: string): string {
  const name = host.toLowerCase()
  const under = (domain: string) => name === domain || name.endsWith(`.${domain}`)
  return under('fcm.googleapis.com') || under('android.googleapis.com') ? 'Google'
    : under('push.services.mozilla.com') ? 'Mozilla'
    : under('push.apple.com') ? 'Apple'
    : under('notify.windows.com') ? 'Microsoft' : ''
}

const PUSH_SENT = 'each incident\'s urgency, condition, device name, incident number and the time the notice was queued. Rule names and measured values stay on the controller.'
const PUSH_SEEN = 'It cannot read the words, but it sees each message go by: when it is sent, which browser it is for, its delivery priority (high for critical, normal for warning and Send test, low for info and recoveries) and that it came from this controller.'

/** What a channel sends and who can read it, one paragraph each. Shown with every channel and in its form, whether
 *  on or off. The facts are the ones the controller's notices carry: alerts.noticeText for ntfy and Telegram,
 *  alerts.PushPayload and pushUrgency for push. For push, host '' is the full explanation shown before opting in. */
export function channelDisclosure(kind: AlertChannelKind, host: string): string[] {
  if (kind === 'webpush') {
    if (!host) {
      return [`When automatic alerts are on, each browser is sent ${PUSH_SENT} The words are encrypted for that browser alone, and its device may show them on the lock screen if its settings allow.`,
        `Every message passes through the push service the browser uses, run by the browser's maker or a company it chose. Each browser's card names its service's host, and its operator where the host makes that plain. ${PUSH_SEEN}`]
    }
    const operator = pushOperator(host)
    return [`Sent: ${PUSH_SENT} The browser's device may show the message on its lock screen.`,
      `Push service: ${host} · Operator: ${operator || 'unknown'}. It sees the sender, the recipient, the send time and the delivery priority; the message text is encrypted.`]
  }
  const facts = 'each incident\'s number, rule name, condition, urgency, category and start and recovery times, with the device name and measured value when the incident has them, and, for port and WireGuard rules, port names, the MAC addresses seen on a ghost port, and each stale peer\'s interface with the first 8 characters of its public key,'
  return [kind === 'telegram'
    ? `When automatic alerts are on, this channel sends ${facts} to Telegram (api.telegram.org) for the chat you set. Telegram and everyone in that chat can read them.`
    : `When automatic alerts are on, this channel sends ${facts} to the ntfy server${host ? ` at ${host}` : ' you set'}, under your topic. The server's operator and anyone who can read that topic can read them.`]
}
const disclosed = (kind: AlertChannelKind, host: string) =>
  channelDisclosure(kind, host).map((text) => <p key={text} className="alerts-text">{text}</p>)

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

/** Only the fields typed are sent: a blank secret keeps the stored one. Kind is fixed once a channel exists. A push
 *  subscription's destination comes from its browser, so only its name and automatic alerts are sent. */
function requestOf(draft: Draft): AlertChannelInput {
  const input: AlertChannelInput = { kind: draft.kind, name: draft.name, enabled: draft.enabled }
  if (draft.kind === 'ntfy') {
    if (draft.serverURL) input.server_url = draft.serverURL
    if (draft.topic) input.topic = draft.topic
    if (draft.clearToken) input.token = ''
    else if (draft.token) input.token = draft.token
  } else if (draft.kind === 'telegram') {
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
 * Alerts → Delivery, below the webhook: the ntfy and Telegram channels, the browsers that receive push alerts, each
 * with its own outbox, and the owner's private-ntfy setting (D24). Saving a channel sends nothing; Send test is the
 * only write that reaches a destination. The notification permission prompt comes only from Turn on push.
 */
export function AlertChannels({ channels, privateNtfy, push, owner, onChannel, onRemoved, onPrivateNtfy }: {
  channels: AlertChannel[]
  privateNtfy: PrivateNtfy
  /** Push subscriptions the controller removed because their push service reported them gone. */
  push: { removed: PushRemoval[] }
  owner: boolean
  /** A channel the controller saved. */
  onChannel: (channel: AlertChannel) => void
  onRemoved: (id: number) => void
  onPrivateNtfy: (setting: PrivateNtfy) => void
}) {
  const others = channels.filter((channel) => channel.kind !== 'webpush')
  const pushes = channels.filter((channel) => channel.kind === 'webpush')
  // This browser's side of push. Reading the support, the permission and the current subscription never prompts.
  const [support] = useState(pushSupport)
  const [permission, setPermission] = useState<NotificationPermission>(() => support === 'supported' ? notificationPermission() : 'default')
  const [local, setLocal] = useState<BrowserSubscription | null>(null)
  // Whether this browser's card is known: 'checking', 'read', or the reason it is not (this browser's subscription,
  // or the controller's list after a lost answer, could not be read). Until it is known, nothing that would replace
  // a subscription is offered.
  const [lookup, setLookup] = useState('checking')
  const [pushName, setPushName] = useState(browserName)
  useEffect(() => {
    if (support !== 'supported') return
    let live = true
    currentSubscription().then((subscription) => { if (live) { setLocal(subscription); setLookup('read') } },
      (cause) => { if (live) setLookup(errorText(cause) || 'unknown error') })
    return () => { live = false }
  }, [support])
  const mine = local ? pushes.find((channel) => channel.endpoint_id === local.endpointID) : undefined
  // The turn-off confirmation is bound to the card it opened on, this browser's then; once this browser's card is
  // another or gone (removed here or elsewhere) it closes. Only one confirmation is open at a time.
  const [confirmOff, setConfirmOff] = useState<AlertChannel | null>(null)
  useEffect(() => { if (confirmOff && mine?.id !== confirmOff.id) setConfirmOff(null) }, [mine, confirmOff])
  // Reads this browser's subscription and the controller's list afresh, and applies the whole list: cards added,
  // changed or removed elsewhere. Ownership is known only when both reads succeed; otherwise the page stays on Check
  // again.
  async function resync() {
    setLookup('checking')
    try {
      const [now, list] = await Promise.all([currentSubscription(), api.alerts()])
      setLocal(now)
      for (const channel of channels) if (!list.channels.some((item) => item.id === channel.id)) onRemoved(channel.id)
      for (const channel of list.channels) onChannel(channel)
      setLookup('read')
    } catch (cause) { setLookup(errorText(cause) || 'unknown error') }
  }
  const [draft, setDraft] = useState<Draft | null>(null)
  const [busy, setBusy] = useState(false)
  // Each outcome is said beside the control that caused it: `form` under the channel form's buttons, `channel-<id>`
  // in that channel's card (a save, or the removal of the card above it), `list` or `push-list` when no card is left
  // to hold it, `push` under This browser for turning push on or off, `private` and `private-form` in the
  // private-ntfy section. Tests keep their own, per channel.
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
    // The notice goes to the next card in the same list, or under that list when none is left.
    const group = channel.kind === 'webpush' ? pushes : others
    const index = group.findIndex((item) => item.id === channel.id)
    const neighbour = group[index + 1] ?? group[index - 1]
    const place = neighbour ? `channel-${neighbour.id}` : channel.kind === 'webpush' ? 'push-list' : 'list'
    const own = channel.kind === 'webpush' && channel.id === mine?.id
    const ok = await act(`channel-${channel.id}`, async () => {
      await api.deleteAlertChannel(channel.id)
      onRemoved(channel.id)
      if (!own) {
        return { place, notice: channel.kind === 'webpush'
          ? `"${channel.name}" removed: the controller deleted its stored push subscription and dropped its queued notices.`
          : `Channel "${channel.name}" removed. Its queued notices were dropped.` }
      }
      return { place, notice: await endLocal(`Push for this browser ("${channel.name}") removed: the controller deleted its stored subscription.`, channel.endpoint_id ?? '') }
    })
    if (ok) { setConfirmRemove(null); focusNext.current = `channel-notice-${place}` }
    else focusNext.current = `channel-confirm-remove-${channel.id}`
  }
  /** Ends this browser's own subscription once the controller has deleted it, and says how that went. Only the
   *  subscription the controller deleted is ended: one another tab made since is left alone. */
  async function endLocal(done: string, endpointID: string) {
    try {
      await unsubscribeBrowser(endpointID)
      setLocal((current) => current?.endpointID === endpointID ? null : current)
      return done
    } catch (cause) { return `${done} This browser could not end its own subscription (${errorText(cause)}); the controller can no longer send to it either way.` }
  }
  function turnOn(event: FormEvent) {
    event.preventDefault()
    // The subscription this page read, which is the only one Turn on may replace.
    const expected = local?.endpointID ?? null
    // The only place the notification permission prompt is asked for: here, in the click, before any await.
    const asked = permission === 'granted' ? Promise.resolve<NotificationPermission>('granted') : requestPermission()
    void act('push', async () => {
      const answer = await asked
      setPermission(answer)
      if (answer !== 'granted') {
        throw new Error(answer === 'denied'
          ? 'Notifications are blocked for this site, so push was not turned on. Allow them in this browser\'s site settings, then try again.'
          : 'Notifications were not allowed, so push was not turned on.')
      }
      const { public_key: key } = await api.pushKey()
      // From the identity check through the write and any cleanup, one tab at a time: two tabs subscribing at once
      // get the same endpoint, and one tab's refusal cleanup would end the subscription the other just stored.
      const [subscription, channel] = await exclusive(async (): Promise<[BrowserSubscription, AlertChannel]> => {
        // Always a new subscription: one this browser still holds may be the one its push service reported gone.
        let subscription: BrowserSubscription
        try { subscription = await subscribeBrowser(key, expected) } catch (cause) {
          if (cause instanceof SubscriptionChanged) await resync()
          throw cause
        }
        const request = { name: pushName, public_key: key, endpoint: subscription.endpoint, keys: subscription.keys }
        try { return [subscription, await api.subscribePush(request)] } catch (cause) {
          // A refusal stored nothing, so the new subscription is ended again.
          if (refused(cause)) {
            await unsubscribeBrowser(subscription.endpointID).catch(() => {})
            throw cause
          }
          // A lost answer may have been stored. The write is never repeated: a repeat could turn back on or recreate
          // a card another session paused or removed meanwhile, and a refusal of it would not mean nothing was
          // stored. The browser keeps its new subscription, and the controller's list says what it holds; until it
          // is read, Turn on is not offered.
          setLocal(subscription)
          let found: AlertChannel | undefined
          try { found = (await api.alerts()).channels.find((item) => item.endpoint_id === subscription.endpointID) } catch (again) {
            setLookup(errorText(again) || 'unknown error')
            throw new Error(`The controller's answer was lost (${errorText(cause)}) and its list could not be read (${errorText(again)}), so whether it stored this browser is not known. This browser kept its new subscription. Use Check again once the controller answers.`)
          }
          if (!found) {
            throw new Error(`The controller's answer was lost (${errorText(cause)}), and it does not hold this browser's subscription. This browser kept its new subscription; turn push on again to store it.`)
          }
          return [subscription, found]
        }
      })
      onChannel(channel)
      setLocal(subscription)
      return { place: 'push', notice: channel.enabled
        ? `Push is on for this browser as "${channel.name}". Nothing was sent; use Send test on its card to check it.`
        : `This browser is subscribed as "${channel.name}". Automatic alerts are off on its card; Send test still works.` }
    }).then((ok) => { if (ok) focusNext.current = 'channel-notice-push' })
  }
  async function turnOff(channel: AlertChannel) {
    const ok = await act('push', async () => {
      // Only the subscription the confirmation was opened for is deleted: another tab may have replaced it since.
      // The check, the delete and the browser's own unsubscribe run as one, with no other tab's Turn on between.
      const notice = await exclusive(async () => {
        if ((await currentSubscription())?.endpointID !== channel.endpoint_id) {
          await resync()
          throw new Error('This browser\'s push subscription changed after this page read it, perhaps in another tab, so nothing was deleted.')
        }
        await api.deleteAlertChannel(channel.id)
        onRemoved(channel.id)
        return endLocal('Push is off for this browser: the controller deleted its stored subscription.', channel.endpoint_id ?? '')
      })
      return { place: 'push', notice }
    })
    if (ok) { setConfirmOff(null); focusNext.current = 'channel-notice-push' }
    else focusNext.current = 'push-confirm-off'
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
    const host = draft.kind !== 'ntfy' ? existing?.host ?? '' : draft.serverURL ? typed : existing?.host ?? ''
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
        {draft.kind === 'webpush' ? null : draft.kind === 'ntfy' ? <>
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
      {disclosed(draft.kind, host)}
      <p className="alerts-text">{draft.kind === 'webpush'
        ? `Only the name and automatic alerts can change here; the browser's endpoint and keys are encrypted by the controller keyring and never shown. Saving sends nothing${existing && existing.enabled && !draft.enabled
          ? `. Turning automatic alerts off keeps this subscription and its delivery results${existing.queued > 0 ? `; its ${decimal(existing.queued)} waiting ${existing.queued === 1 ? 'notice is' : 'notices are'} cancelled` : ''}` : ''}.`
        : <>{draft.kind === 'ntfy'
          ? `HTTPS only; redirects are not followed. ${privateNtfy.allowed ? 'Servers at private addresses are allowed (see Private ntfy servers below).' : 'Servers at private addresses and .local names are refused while Private ntfy servers is blocked.'}`
          : 'Sends only to api.telegram.org over HTTPS; redirects are not followed.'}
          {' '}The destination and token are encrypted by the controller keyring and never shown again. Saving sends nothing{existing ? ' and drops this channel\'s waiting notices' : ''}.</>}</p>
      <div className="alerts-actions">
        <Button type="submit" kind="primary" disabled={busy}>Save channel</Button>
        <Button disabled={busy} onClick={() => close(draft.id)}>Cancel</Button>
      </div>
      {said('form')}
    </form>
  })()

  const card = (channel: AlertChannel) => {
    const testing = tests[channel.id]?.revision === channel.revision ? tests[channel.id] : undefined
    const editingThis = draft?.id === channel.id
    return <article key={channel.id} className="alerts-channel" aria-labelledby={`alerts-channel-${channel.id}`}>
      <h3 id={`alerts-channel-${channel.id}`} className="alerts-heading">{channel.name} <span className="alerts-reason">· {KIND_WORD[channel.kind] ?? channel.kind}{channel.id === mine?.id ? ' · this browser' : ''}</span></h3>
      <PropList>
        <PropRow label={channel.kind === 'webpush' ? 'Push service' : 'Destination'}>{channel.host || 'Unavailable'}</PropRow>
        <PropRow label="Automatic alerts">{channel.enabled ? 'On' : 'Off'}</PropRow>
        <PropRow label="Waiting to send">{channel.queued === 0 ? 'None' : `${decimal(channel.queued)} ${channel.queued === 1 ? 'notice' : 'notices'}`}</PropRow>
        <PropRow label="Last alert attempt">{when(channel.last_attempt_at)}</PropRow>
        <PropRow label={channel.kind === 'webpush' ? 'Last accepted by push service' : 'Last successful alert'}>{when(channel.last_success_at)}</PropRow>
      </PropList>
      {channel.last_error && <StateLine tone="warning">This channel needs attention: {channel.last_error}</StateLine>}
      {disclosed(channel.kind, channel.host)}
      {owner && <div className="alerts-actions">
        <Button disabled={busy || editing} data-focus={`channel-edit-${channel.id}`}
          onClick={() => open({ ...blank(channel.kind), id: channel.id, name: channel.name, enabled: channel.enabled })}>Edit {channel.name}</Button>
        {/* Pending, the button stays focusable (aria-disabled, guarded here): disabling it would drop focus. */}
        <Button disabled={busy || editingThis} aria-disabled={testing?.pending || undefined}
          onClick={() => { if (!testing?.pending) void test(channel) }}>Send test to {channel.name}</Button>
        {confirmRemove === channel.id
          ? <span className="alerts-confirm" role="group" aria-labelledby={`alerts-remove-${channel.id}`}><span id={`alerts-remove-${channel.id}`}>Remove {channel.name}? {channel.queued > 0
            ? `Its ${decimal(channel.queued)} waiting ${channel.queued === 1 ? 'notice is' : 'notices are'} dropped, and`
            : 'Its'} delivery results are removed from every incident.{channel.kind !== 'webpush' ? ''
              : channel.id === mine?.id ? ' The controller deletes the stored subscription, and this browser\'s own subscription is ended too.'
              : support === 'supported' && lookup !== 'read' ? ' The controller deletes its copy of the subscription and stops sending to it. Whether it is this browser\'s could not be read; the browser that holds it may keep its own subscription, and turning push on there again replaces it.'
              : ' The controller deletes its copy of the subscription and stops sending to that browser. The browser may keep its own subscription; turning push on there again replaces it.'}</span>
            <Button disabled={busy} data-focus={`channel-confirm-remove-${channel.id}`} onClick={() => void remove(channel)}>Confirm removal</Button>
            {/* Focus opens on Cancel, so a second Enter never deletes. */}
            <Button disabled={busy} data-focus={`channel-cancel-remove-${channel.id}`} onClick={() => { setConfirmRemove(null); focusNext.current = `channel-remove-${channel.id}` }}>Cancel</Button></span>
          : <Button disabled={busy || editing} data-focus={`channel-remove-${channel.id}`}
            onClick={() => { setConfirmRemove(channel.id); setConfirmOff(null); setOutcome(null); focusNext.current = `channel-cancel-remove-${channel.id}` }}>Remove {channel.name}</Button>}
      </div>}
      {testing?.pending && <p className="alerts-notice" role="status">Sending test to &quot;{channel.name}&quot;…</p>}
      {testing?.error && <StateLine tone="critical">{testing.error}</StateLine>}
      {testing?.notice && <p className="alerts-notice" role="status">{testing.notice}</p>}
      {said(`channel-${channel.id}`)}
      {editingThis && form}
    </article>
  }

  // This browser's part of push: what it can do, said without prompting, and the one control that may prompt.
  const blocked = <p className="alerts-text">Notifications are blocked for this site in this browser&apos;s settings{mine ? ', so alerts sent here are not shown' : ''}. Allow them there and reload this page; the controller cannot ask again.</p>
  const thisBrowser = support === 'demo'
    ? <p className="alerts-text">Push notifications are not available in the demo.</p>
    : support === 'insecure'
      ? <p className="alerts-text">Push needs the controller opened over HTTPS. This page is not a secure context, so this browser cannot turn push on.</p>
      : support === 'unsupported'
        ? <>
          <p className="alerts-text">This browser does not offer Web Push. On iPhone and iPad (iOS 16.4 or later), push works only in the app added to the Home Screen:</p>
          <p className="alerts-text"><strong>Share → Add to Home Screen, then open it from there.</strong></p>
        </>
        : lookup === 'checking'
          ? <p className="alerts-text" role="status">Checking this browser&apos;s push subscription…</p>
          : mine
            ? <>
              <p className="alerts-text">This browser is subscribed as &quot;{mine.name}&quot;{mine.enabled ? '' : ', with automatic alerts off'}.</p>
              {permission === 'denied' && blocked}
              {owner && (confirmOff
                ? <div className="alerts-actions"><span className="alerts-confirm" role="group" aria-labelledby="alerts-push-off">
                  <span id="alerts-push-off">Turn off push in this browser? The controller deletes &quot;{mine.name}&quot;: its stored subscription, {mine.queued > 0
                    ? `its ${decimal(mine.queued)} waiting ${mine.queued === 1 ? 'notice' : 'notices'}, `
                    : ''}and its delivery results on every incident. This browser&apos;s own subscription is ended too. To pause instead, use Edit {mine.name} and turn automatic alerts off: that keeps the subscription and its delivery results{mine.queued > 0
                    ? `, but cancels its ${decimal(mine.queued)} waiting ${mine.queued === 1 ? 'notice' : 'notices'}` : ''}.</span>
                  <Button disabled={busy} data-focus="push-confirm-off" onClick={() => void turnOff(confirmOff)}>Confirm turning off</Button>
                  <Button disabled={busy} data-focus="push-cancel-off" onClick={() => { setConfirmOff(null); focusNext.current = 'push-turn-off' }}>Cancel</Button></span></div>
                : <div className="alerts-actions"><Button disabled={busy || editing} data-focus="push-turn-off"
                  onClick={() => { setConfirmOff(mine); setConfirmRemove(null); setOutcome(null); focusNext.current = 'push-cancel-off' }}>Turn off push in this browser</Button></div>)}
            </>
            : lookup !== 'read'
              ? <>
                <StateLine tone="warning">{`Whether one of the cards below is this browser could not be checked (${lookup}). Nothing here will replace a subscription until it is.`}</StateLine>
                <div className="alerts-actions"><Button disabled={busy} onClick={() => void resync()}>Check again</Button></div>
              </>
              : permission === 'denied'
                ? blocked
                : owner
                  ? <form onSubmit={turnOn}>
                    {local && <p className="alerts-text">This browser still holds a push subscription the controller no longer has. Turning push on replaces it with a new one.</p>}
                    <fieldset className="alerts-fields" disabled={busy || editing}>
                      <Field label="Name for this browser" value={pushName} required maxLength={40} autoComplete="off" onChange={(event) => setPushName(event.target.value)} />
                    </fieldset>
                    <p className="alerts-text">{permission === 'granted'
                      ? 'Notifications are already allowed for this site, so Turn on does not ask again.'
                      : 'When you press Turn on, this browser asks whether this site may show notifications. It never asks before.'}</p>
                    {pushes.length < MAX_PUSH
                      ? <div className="alerts-actions"><Button type="submit" kind="primary" disabled={busy || editing}>Turn on push in this browser</Button></div>
                      : <p className="alerts-note">{MAX_PUSH} browsers is the most the controller keeps. Remove one to add this browser.</p>}
                  </form>
                  : <p className="alerts-text">Only the controller owner can turn push on.</p>

  return <>
    <section className="alerts-section alerts-delivery" aria-labelledby="alerts-channels-heading">
      <h2 id="alerts-channels-heading" className="alerts-heading">ntfy and Telegram channels</h2>
      <p className="alerts-text">Each channel has its own queue, so a channel that is down or slow never delays the webhook or another channel. A notice that cannot be delivered gets up to three attempts in total, five minutes apart, and is dropped after 30 minutes. Each channel holds at most 50 waiting notices; the webhook holds 100.</p>
      {owner && others.length > 0 && <p className="alerts-text">Send test sends one test notification now, even when automatic alerts are off. It is never queued or retried, and carries no incident details.</p>}
      {others.length === 0 && <p className="alerts-text">No channels yet.</p>}
      {others.map(card)}
      {said('list')}
      {!owner && others.length > 0 && <p className="alerts-note">Only the controller owner can change or test channels.</p>}
      {owner && !editing && (others.length < MAX_CHANNELS
        ? <div className="alerts-actions"><Button kind="primary" disabled={busy} data-focus="channel-add" onClick={() => open(blank('ntfy'))}>Add a channel</Button></div>
        : <p className="alerts-note">{MAX_CHANNELS} channels is the most the controller keeps. Remove one to add another.</p>)}
      {owner && draft?.id == null && form}
    </section>
    <section className="alerts-section alerts-delivery" aria-labelledby="alerts-push-heading">
      <h2 id="alerts-push-heading" className="alerts-heading">Browser push notifications</h2>
      <p className="alerts-text">Each browser that turns push on gets its own card and queue, so a browser that is gone or offline never delays anything else. A notification can appear about an hour after its notice was queued: the last attempt to send it starts within 30 minutes, and the push service may hold it about 30 more for an offline browser. Where a notification shows a time, it is when the notice was queued.</p>
      {disclosed('webpush', '')}
      <div className="alerts-channel" role="group" aria-labelledby="alerts-push-this">
        <h3 id="alerts-push-this" className="alerts-heading">This browser</h3>
        {thisBrowser}
        {said('push')}
      </div>
      {push.removed.map((removal) => <StateLine key={`${removal.at}-${removal.name}`} tone="warning">
        {`"${removal.name}" was removed on ${dateTime(removal.at)}: its push service (${removal.host}) reported that the subscription no longer exists. Turn push on again in that browser to get alerts there.`}
      </StateLine>)}
      {pushes.length === 0 && <p className="alerts-text">No browsers receive push alerts yet.</p>}
      {owner && pushes.length > 0 && <p className="alerts-text">Send test sends one test notification to that browser now, even when its automatic alerts are off. It is never queued or retried, and carries no incident details.</p>}
      {!owner && pushes.length > 0 && <p className="alerts-note">Only the controller owner can change, test or remove a browser.</p>}
      {pushes.map(card)}
      {said('push-list')}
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
