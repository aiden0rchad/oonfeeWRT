import { useEffect, useId, useRef, useState } from 'react'
import { ApiError, api } from '../lib/api'
import type { SpeedTestProviderID, SpeedTestProviderSetting } from '../lib/api'
import { Banner, Button, Field } from '../components/ui'
import { dateTime } from '../lib/format'

const providerName: Record<SpeedTestProviderID, string> = { cloudflare: 'Cloudflare', librespeed: 'LibreSpeed' }

/**
 * The provider line beside the speed-test disclosure (Phase 23), and for the
 * Owner the form that changes it. Saving contacts no provider; the card reads
 * the disclosure again afterwards, so the next Run names the new provider and
 * endpoint before anything is sent. While the form is open the card keeps
 * Run disabled, so a test never starts against the provider being replaced.
 * A Run pressed under the old disclosure is refused by the controller as a
 * changed plan.
 */
export function SpeedTestProvider({ setting, owner, locked, onSaved, onEditingChange }: {
  setting: SpeedTestProviderSetting | undefined
  /** Only the Owner can change the provider; everyone else reads it. */
  owner: boolean
  /** A test is starting or running: the provider is not changed under it. */
  locked: boolean
  /** The setting was saved (the saved setting) or found changed (none): read the disclosure again. */
  onSaved: (saved?: SpeedTestProviderSetting) => void
  /** The form opened or closed. */
  onEditingChange?: (editing: boolean) => void
}) {
  const [open, setOpen] = useState(false)
  // Empty until the Owner picks one, for a saved provider this controller does not recognise.
  const [choice, setChoice] = useState<SpeedTestProviderID | ''>('cloudflare')
  const [serverURL, setServerURL] = useState('')
  const [password, setPassword] = useState('')
  const [revision, setRevision] = useState(0)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const formID = useId()
  const first = useRef<HTMLFieldSetElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const returnFocus = useRef(false)

  useEffect(() => {
    onEditingChange?.(open)
    if (open) {
      const options = first.current
      ;(options?.querySelector<HTMLInputElement>('input:checked') ?? options?.querySelector<HTMLInputElement>('input'))?.focus()
      return
    }
    if (returnFocus.current) { returnFocus.current = false; trigger.current?.focus() }
  }, [open, onEditingChange])

  if (!setting) return null

  const current = providerName[setting.provider] ?? (setting.provider || 'Unknown')
  const known = setting.provider === 'cloudflare' || setting.provider === 'librespeed'
  function begin() {
    if (!setting) return
    // A LibreSpeed setting that cannot be used reopens on LibreSpeed with the
    // address to enter again, so saving the password alone never switches
    // tests to Cloudflare; an unrecognised provider waits for a choice.
    setChoice(known ? setting.provider as SpeedTestProviderID : '')
    setServerURL(setting.provider === 'librespeed' && !setting.error ? setting.server_url : '')
    setRevision(setting.revision); setPassword(''); setError(''); setNotice(''); setOpen(true)
  }
  function close() { returnFocus.current = true; setOpen(false); setPassword(''); setError('') }
  async function submit(event: React.FormEvent) {
    event.preventDefault()
    if (!choice) { setError('Choose where tests run against'); return }
    setBusy(true); setError('')
    try {
      await api.reauthenticate(password)
      const { changed, ...saved } = await api.setSpeedTestProvider(choice, choice === 'librespeed' ? serverURL : '', revision)
      close()
      setNotice(changed
        ? `Provider changed to ${providerName[saved.provider]}. Nothing was sent to it; the next test uses it once you press Run.`
        : 'Nothing changed.')
      // The provider line and the editor show the saved setting at once; Run waits for its disclosure.
      onSaved(saved)
    } catch (cause) {
      const message = cause instanceof Error ? cause.message : String(cause)
      if (cause instanceof ApiError && cause.status === 409) {
        close(); setNotice(`Nothing was changed: ${message}`); onSaved()
      } else setError(message)
    } finally { setPassword(''); setBusy(false) }
  }

  return (
    <div className="speedtest-provider">
      <div className="speedtest-provider-line">
        <span>
          Provider: <strong>{current}</strong>{setting.error && ' (the saved setting cannot be used)'}
          {setting.provider === 'librespeed' && setting.server_url && <> at <span className="speedtest-provider-url">{setting.server_url}</span></>}
          {setting.changed_at == null ? ' (the default)' : ` · chosen by ${setting.changed_by || 'an Owner'} ${dateTime(setting.changed_at)}`}
        </span>
        {owner && !open && (
          <Button ref={trigger} disabled={locked || busy} aria-expanded={false} aria-controls={formID} onClick={begin}>Change provider</Button>
        )}
        {!owner && <span className="speedtest-provider-who">Only the Owner can change it.</span>}
      </div>
      {setting.error && (
        <div role="alert">
          <Banner tone="critical" expanded>
            {setting.error}. {!owner
              ? 'Ask an Owner to choose the provider again.'
              : open
                ? (setting.provider === 'librespeed' ? 'Enter the LibreSpeed server address again, or choose Cloudflare.' : 'Choose a provider.')
                : setting.provider === 'librespeed'
                  ? 'Choose Change provider and enter the address again, without a user name or password.'
                  : 'Choose Change provider and pick a provider again.'}
          </Banner>
        </div>
      )}
      <div role="status">{notice && <p className="speedtest-provider-notice">{notice}</p>}</div>
      {owner && open && (
        <form id={formID} className="speedtest-provider-form" aria-label="Change speed-test provider"
          onSubmit={(event) => void submit(event)}
          onKeyDown={(event) => {
            if (event.key !== 'Escape' || busy) return
            event.preventDefault()
            close()
          }}>
          {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
          <fieldset ref={first} disabled={busy}>
            <legend>Where tests run against</legend>
            <label className="speedtest-provider-option">
              <input type="radio" name={`${formID}-provider`} value="cloudflare" required checked={choice === 'cloudflare'} onChange={() => setChoice('cloudflare')} />
              <span>
                <strong>Cloudflare</strong> (the default)
                <small>speed.cloudflare.com, at the fixed endpoints Cloudflare’s speedtest repository documents.</small>
              </span>
            </label>
            <label className="speedtest-provider-option">
              <input type="radio" name={`${formID}-provider`} value="librespeed" checked={choice === 'librespeed'} onChange={() => setChoice('librespeed')} />
              <span>
                <strong>A LibreSpeed server you run</strong>
                <small>
                  Tests go to the server address you enter; public LibreSpeed servers are not offered. A server on this
                  network measures the local network, not your internet connection.
                </small>
              </span>
            </label>
          </fieldset>
          {choice === 'librespeed' && (
            <Field label="LibreSpeed server address" type="url" required disabled={busy} value={serverURL} inputMode="url"
              placeholder="https://speed.example.net/" spellCheck={false} autoComplete="off"
              aria-describedby={`${formID}-url-hint`} onChange={(event) => setServerURL(event.target.value)} />
          )}
          {choice === 'librespeed' && (
            <p id={`${formID}-url-hint`} className="speedtest-provider-hint">
              The address of the folder that holds LibreSpeed’s <code>backend/</code>: http:// or https://, a host on
              this network or the internet (not localhost or another loopback address), and an optional path; no user name,
              password, query or fragment. The controller connects directly, never through a proxy, and downloads
              from <code>backend/garbage.php</code> and uploads to <code>backend/empty.php</code> under it.
            </p>
          )}
          <Field label="Your controller password" type="password" required disabled={busy} value={password}
            autoComplete="current-password" onChange={(event) => setPassword(event.target.value)} />
          <p className="speedtest-provider-hint">Saving sends nothing to the provider. The change is recorded in the audit log.</p>
          <div className="speedtest-launch-actions">
            <Button type="submit" kind="primary" disabled={busy}>{busy ? 'Saving…' : 'Save provider'}</Button>
            <Button disabled={busy} onClick={close}>Cancel</Button>
          </div>
        </form>
      )}
    </div>
  )
}
