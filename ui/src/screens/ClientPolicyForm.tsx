import { useEffect, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import { api } from '../lib/api'
import { isDemo } from '../lib/mode'
import type { Client, PolicyClient } from '../lib/api'
import { Banner, Button, Field } from '../components/ui'

/**
 * A client's desired policy: block, fixed IPv4 and group. One form for both
 * places it is offered, the Policy screen's editor and the client panel's
 * Manage tab, so the wording and the conditions of the block cannot drift
 * apart: the same checkbox label and scope sentence, Save enabled only with
 * edits and while no save runs, and Save records desired state only.
 */
export function ClientPolicyForm({ client, onSaved, onCancel, onBusy }: {
  client: Client
  onSaved: (client: PolicyClient) => Promise<void>
  onCancel: () => void
  /** True while a save is running, so the caller can hold its subject and refuse to close. */
  onBusy?: (busy: boolean) => void
}) {
  // Untouched fields follow refreshed desired state; only the operator's edits are sent.
  const [changes, setChanges] = useState<{ blocked?: boolean; fixed_ip?: string; group?: string }>({})
  const blocked = changes.blocked ?? client.blocked
  const fixedIP = changes.fixed_ip ?? client.fixed_ip ?? ''
  const group = changes.group ?? client.group ?? ''
  const hasChanges = Object.keys(changes).length > 0
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const reportBusy = useRef(onBusy)
  reportBusy.current = onBusy
  // Unmounted mid-save (the page was left): nothing is held any more.
  useEffect(() => () => reportBusy.current?.(false), [])

  async function save(event: FormEvent) {
    event.preventDefault()
    if (!hasChanges) return
    // Told in the same event as the click, so the caller holds its subject before anything else can happen.
    setBusy(true)
    reportBusy.current?.(true)
    setError('')
    try {
      const response = await api.saveClientPolicy(client.mac, {
        ...changes,
        ...(changes.fixed_ip !== undefined ? { fixed_ip: fixedIP.trim() } : {}),
        ...(changes.group !== undefined ? { group: group.trim() } : {}),
      })
      await onSaved(response.client)
      setChanges({})
    } catch (requestError) {
      setError(requestError instanceof Error ? requestError.message : String(requestError))
    } finally {
      setBusy(false)
      reportBusy.current?.(false)
    }
  }

  return (
    <form onSubmit={save} style={{ display: 'grid', gap: 13 }}>
      <div style={{ ...hintStyle, overflowWrap: 'anywhere' }}><code>{client.mac}</code>{client.ipv4 ? ` · observed ${client.ipv4}` : ''}</div>
      {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
      <label style={checkStyle}>
        <input type="checkbox" checked={blocked} disabled={busy} onChange={(event) => setChanges({ ...changes, blocked: event.target.checked })} />
        Block IPv4 and IPv6 managed-zone forwarded traffic
      </label>
      <div style={hintStyle}>
        Covers every routed destination, including a foreign management LAN. Router input such as
        DHCP/DNS and same-L2 traffic are excluded. Blocking affects new routed flows; existing
        conntrack sessions may continue until expiry.
      </div>
      <Field label="Fixed IPv4 (blank clears)" placeholder="192.168.20.50" disabled={busy} value={fixedIP} onChange={(event) => setChanges({ ...changes, fixed_ip: event.target.value })} />
      <Field label="Client group (blank clears)" maxLength={128} disabled={busy} value={group} onChange={(event) => setChanges({ ...changes, group: event.target.value })} />
      <Banner tone="accent">
        Save records desired state only. Preview shows concrete firewall and DHCP sections per gateway.
      </Banner>
      <div style={{ display: 'flex', gap: 8 }}>
        <Button kind="primary" type="submit" disabled={busy || !hasChanges || isDemo}>{busy ? 'Saving…' : 'Save client policy'}</Button>
        <Button disabled={busy} onClick={onCancel}>Cancel</Button>
      </div>
    </form>
  )
}

const checkStyle = { display: 'flex', alignItems: 'center', gap: 7, fontSize: 12 }
const hintStyle = { color: 'var(--text-muted)', fontSize: 12 }
