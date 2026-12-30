import { useRef } from 'react'
import { isDemo } from '../lib/mode'
import type { SessionInfo, ControllerUpdateStatus } from '../lib/api'
import { Banner, Button, CopyButton } from '../components/ui'
import { Disclosure, Group, Row } from '../components/SettingsParts'
import { ControllerSelfUpdate } from './ControllerSelfUpdate'
import { dateTimeIso, UNKNOWN } from '../lib/format'

const upgradeGuide = 'https://aiden0rchad.github.io/oonfeeWRT/installation/upgrades'

function displayTime(value?: string) {
  if (!value) return 'Not checked'
  const text = dateTimeIso(value)
  return text === UNKNOWN ? 'Unavailable' : text
}

function stateLabel(status: ControllerUpdateStatus | null, error: string) {
  if (error) return "Couldn't check for updates"
  if (!status) return 'Checking…'
  if (status.state === 'available') return `Update available — ${status.latest_tag}`
  if (status.state === 'current') return `You're up to date — ${status.current_version}`
  if (status.state === 'unknown') return "Can't tell which version this is"
  return "Couldn't check for updates"
}

export function ControllerUpdates({
  status,
  error = '',
  refreshing = false,
  checkNote = false,
  onRefresh,
  session,
}: {
  status: ControllerUpdateStatus | null
  error?: string
  refreshing?: boolean
  checkNote?: boolean
  onRefresh?: () => void
  session: SessionInfo
}) {
  const envBlock = useRef<HTMLElement>(null)
  const composeBlock = useRef<HTMLElement>(null)
  const available = !error && status?.state === 'available' && status.update_available &&
    Boolean(status.latest_tag && status.latest_version && status.release_url)
  const readOnly = session.role === 'viewer'
  const canCheck = session.role === 'owner' || session.role === 'admin'

  return <div className="controller-updates settings-sections">
    <Group title="Controller release status" anchor="updates-status" actions={
      canCheck && <Button disabled={refreshing} onClick={onRefresh}>{refreshing ? 'Checking…' : 'Check now'}</Button>
    }>
      <div className="controller-update-summary" aria-live="polite">
        <p className="controller-update-state" data-state={error ? 'unavailable' : status?.state ?? 'loading'}>{stateLabel(status, error)}</p>
        <div className="controller-update-facts">
          <Row label="Installed version"><code>{status?.current_version || 'Unknown'}</code></Row>
          <Row label="Latest release">{status?.latest_tag ? <code>{status.latest_tag}</code> : 'Unavailable'}</Row>
          <Row label="Last checked">{displayTime(status?.checked_at)}</Row>
          <Row label={isDemo ? 'Next automatic check (sample)' : 'Next automatic check'}>{displayTime(status?.next_check_at)}</Row>
        </div>
        {error
          ? <div role="alert"><Banner tone="warning">The browser could not read controller release status: {error}. This installation is not being reported as current.</Banner></div>
          : status && <p className="settings-note">{status.message}</p>}
        {status?.error && <div role="status"><Banner tone="warning">{status.error.message}</Banner></div>}
        {/* The demo never leaves the page: its release is synthetic, so there are no notes to open. */}
        {status?.release_url && (isDemo
          ? <p className="settings-note">Release notes: none, because this release is made up for the demo.</p>
          : <p className="settings-note"><a href={status.release_url} target="_blank" rel="noreferrer">View trusted release notes for {status.latest_tag}</a></p>)}
        {checkNote && !status?.error && !error && <p role="status" className="settings-note">Checked a moment ago — try again in a minute.</p>}
        <p className="settings-note controller-update-cache-note">{isDemo ? 'The demo never checks: the times above are made up.' : 'Checks run automatically about twice a day.'}</p>
      </div>
    </Group>

    {/* The demo shows the owner's panel with a plan that is never ready, so its button stays disabled. */}
    {!error && status?.install_kind === 'binary' && status.install && (session.role === 'owner' || isDemo) &&
      <ControllerSelfUpdate plan={status.install} currentVersion={status.current_version} session={session} onChanged={onRefresh} />}

    {available ? <Group title={`Upgrade to ${status!.latest_tag}`} anchor="updates-upgrade">
      <div className="controller-update-instructions">
        {readOnly && <Banner tone="warning">You have read-only controller access. Ask the deployment owner to review, back up, and perform the upgrade.</Banner>}
        <p>{isDemo ? 'On a real controller you would read the release notes first. Here the steps are shown only for their layout.' : 'Read the release notes, then follow the steps below.'}</p>
        <ol>
          <li>Finish Apply, backup, restore, diagnostics, RF scan, and optional-package operations.</li>
          <li>Back up and verify the matching database, keyring, and runtime passphrase. Retain the old image or binary for rollback.</li>
          <li>Keep the existing controller data volume and passphrase. Never run old and new controllers against the same files.</li>
        </ol>
        {status!.install_kind !== 'binary' && <>
          <h3>Docker Compose</h3>
          <p>From the deployment's Compose directory, set the validated release tag in its <code>.env</code>:</p>
          <pre><code ref={envBlock}>{`OONFEE_VERSION=${status!.latest_tag}`}</code></pre>
          <CopyButton target={envBlock} label="Copy release environment line" />
          <p>Then pull that service image and recreate the controller container:</p>
          <pre><code ref={composeBlock}>{`docker compose pull oonfeewrt\ndocker compose up -d oonfeewrt`}</code></pre>
          <CopyButton target={composeBlock} label="Copy Docker Compose commands" />
          <p>Confirm the service is running, check the executable version, and sign in after restart. Preserve the existing volume and passphrase throughout.</p>
        </>}
        {status!.install_kind !== 'container' && <>
          <h3>Standalone binary</h3>
          <p>Download the release archives and checksums from the {isDemo ? 'project\'s trusted release page' : 'trusted release link above'}, verify the checksum, stop the old daemon cleanly, replace the executable, and restart it with the unchanged data directory and passphrase source.</p>
        </>}
        <p>{isDemo ? 'The complete upgrade and rollback guide is in the project documentation.' : <a href={upgradeGuide} target="_blank" rel="noreferrer">Read the complete upgrade and rollback guide</a>}</p>
      </div>
    </Group> : <p className="settings-note">
      No target-specific commands are shown until the controller has validated a strictly newer published stable release.
      For planned binary or container maintenance, use the {isDemo ? 'upgrade and rollback guide in the project documentation' : <a href={upgradeGuide} target="_blank" rel="noreferrer">upgrade and rollback guide</a>} and retain a matching recovery unit.
    </p>}

    <Disclosure summary="What this check does and doesn't do">
      <p>The controller—not this browser—checks the public GitHub Releases API. It sends no credentials, account details, controller identity, or router inventory. GitHub and the network path can still observe the controller's ordinary public request IP and transport metadata.</p>
      <p>This checks only the oonfeeWRT controller executable's published stable version. It is separate from OpenWrt router firmware and cannot establish either the controller's or the routers' security posture.</p>
      <p>Read the release notes for security changes; an update notice does not establish that this controller is vulnerable or secure.</p>
      <p>This does not assess the controller's or the routers' security.</p>
    </Disclosure>
  </div>
}
