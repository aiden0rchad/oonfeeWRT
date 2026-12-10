import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, ApiError, currentControllerInstance, type ControllerInstallPlan, type ControllerUpdateJob, type ControllerUpdateLast, type SessionInfo } from '../lib/api'
import { Banner, Button, Field, Notice } from '../components/ui'
import { Group, Row } from '../components/SettingsParts'
import { dateTimeIso } from '../lib/format'

const phaseLabel: Record<ControllerUpdateJob['phase'], string> = {
  downloading: 'Downloading and checking the signature',
  verifying: 'Checking the download',
  backing_up: 'Taking a portable backup',
  restarting: 'Restarting',
}

/** How long one restart probe may take, and how often one is sent. */
const probeTimeoutMs = 4000
const probeEveryMs = 1500

/** One bounded look at the controller: the HTTP status (0 when nothing
 *  answered) and which controller instance answered. */
async function probe(): Promise<{ status: number; instance: string }> {
  const abort = new AbortController()
  const timer = window.setTimeout(() => abort.abort(), probeTimeoutMs)
  try {
    const resp = await fetch('/api/v1/session', { cache: 'no-store', credentials: 'same-origin', signal: abort.signal })
    return { status: resp.status, instance: resp.headers?.get('X-OonfeeWRT-Instance') ?? '' }
  } catch {
    return { status: 0, instance: '' }
  } finally {
    window.clearTimeout(timer)
  }
}

function errorText(error: unknown) {
  if (error instanceof ApiError && error.body && typeof error.body === 'object' &&
    typeof (error.body as { error?: unknown }).error === 'string') return (error.body as { error: string }).error
  return error instanceof Error ? error.message : String(error)
}

function errorCode(error: unknown) {
  if (error instanceof ApiError && error.body && typeof error.body === 'object') {
    const code = (error.body as { code?: unknown }).code
    if (typeof code === 'string') return code
  }
  return ''
}

/** The password confirmation lapsed: 428 reauth_required, or 403 from an older controller. */
function needsReauth(error: unknown) {
  return error instanceof ApiError && (error.status === 428 || error.status === 403 || errorCode(error) === 'reauth_required')
}

function minutes(seconds: number) {
  const m = Math.round(seconds / 60)
  return m === 1 ? 'one minute' : `${m} minutes`
}

function when(ms?: number) {
  return ms ? dateTimeIso(new Date(ms).toISOString()) : ''
}

/** A path, with break points offered after each separator. */
function Path({ value }: { value: string }) {
  return <code className="controller-self-update-wrap">{value}</code>
}

/** A fingerprint, breaking only between its colon-separated groups. */
function Fingerprint({ value }: { value: string }) {
  const groups = value.split(':')
  return <code className="controller-self-update-fingerprint">
    {groups.map((group, index) => <span key={index}>{group}{index < groups.length - 1 ? ':' : ''}<wbr /></span>)}
  </code>
}

function Running({ version }: { version: string }) {
  return <span className="controller-self-update-running">Running now: <code>{version}</code></span>
}

const auditNote = 'The controller audit log (Insights, Logs, Audit) has the full record; read it before trying the same version again.'

/** The last update that reached the restart, as the journal recorded it. */
function LastOutcome({ last, current }: { last: ControllerUpdateLast; current: string }) {
  const backup = last.backup_file && <span className="controller-self-update-line">The portable backup taken before it is <Path value={last.backup_file} />.</span>
  switch (last.state) {
    case 'completed':
      return <div role="status" className="controller-self-update-outcome" data-outcome="completed">
        <Banner tone="accent">Updated from {last.from_version} to {last.to_tag}{last.finished_at ? ` on ${when(last.finished_at)}` : ''}.
          {last.previous && <span className="controller-self-update-line">The previous executable is kept at <Path value={last.previous} />.</span>}{backup}</Banner>
      </div>
    case 'rolled_back':
      return <div role="alert" className="controller-self-update-outcome" data-outcome="rolled_back">
        <Banner tone="critical" expanded>
          <strong>The update to {last.to_tag} was rolled back.</strong> {last.reason}
          <Running version={current} />{backup}
          <span className="controller-self-update-line">{auditNote}</span>
        </Banner>
      </div>
    case 'failed':
    case 'interrupted':
      return <div role="alert" className="controller-self-update-outcome" data-outcome={last.state}>
        <Banner tone="warning" expanded>
          <strong>The update to {last.to_tag} didn't finish.</strong> {last.reason}
          <Running version={current} />{backup}
          <span className="controller-self-update-line">{auditNote}</span>
        </Banner>
      </div>
    default:
      return <div role="status" className="controller-self-update-outcome" data-outcome="checking">
        <Banner tone="accent">{last.to_tag} has started and is being checked. If it doesn't stay healthy, {last.from_version} takes over again on its own.</Banner>
      </div>
  }
}

/** What to do after a refusal, by its code. */
function nextStep(code: string | undefined, source: string): ReactNode {
  switch (code) {
    case 'not_signed_yet':
      return 'Wait until the release has been signed, then try again.'
    case 'signature_invalid':
    case 'manifest_invalid':
    case 'tag_mismatch':
    case 'checksum_mismatch':
    case 'size_mismatch':
      return <>Releases come from <Path value={source} />. Check that this is where you expect before trying again; a genuine release always matches.</>
    case 'backup_failed':
      return 'Check the free space in the controller\'s data folder, then try again.'
    case 'download_failed':
    case 'download_interrupted':
      return 'Check the controller host\'s connection to the release source, then try again.'
    default:
      return null
  }
}

export function ControllerSelfUpdate({ plan, currentVersion, session, onChanged }: {
  plan: ControllerInstallPlan
  currentVersion: string
  session: SessionInfo
  onChanged?: () => void
}) {
  const [reviewing, setReviewing] = useState(false)
  const [reviewedPlan, setReviewedPlan] = useState<string | undefined>()
  const [planChanged, setPlanChanged] = useState(false)
  const [passphrase, setPassphrase] = useState('')
  const [confirm, setConfirm] = useState('')
  const [acknowledged, setAcknowledged] = useState(false)
  const [reauthPassword, setReauthPassword] = useState('')
  const [reauthUntil, setReauthUntil] = useState(session.reauthenticated_until ?? 0)
  const [pendingCancel, setPendingCancel] = useState(false)
  const [busy, setBusy] = useState<'' | 'reauth' | 'start' | 'cancel'>('')
  const [error, setError] = useState('')
  const [job, setJob] = useState<ControllerUpdateJob | undefined>(plan.job)
  const [answering, setAnswering] = useState<'waiting' | 'back' | 'unknown'>('waiting')
  const [probeRound, setProbeRound] = useState(0)
  const [rechecking, setRechecking] = useState(false)
  const [waited, setWaited] = useState(0)
  const [reconnecting, setReconnecting] = useState(false)
  const mounted = useRef(true)
  // The controller instance that accepted the update; a different one answering means it restarted.
  const instance = useRef('')
  const opener = useRef<HTMLButtonElement>(null)
  const reasonNote = useRef<HTMLParagraphElement>(null)
  const reviewHeading = useRef<HTMLHeadingElement>(null)
  const exportFields = useRef<HTMLFormElement>(null)
  const reauthField = useRef<HTMLInputElement>(null)
  const progressHeading = useRef<HTMLHeadingElement>(null)
  const signIn = useRef<HTMLButtonElement>(null)
  const cancelButton = useRef<HTMLButtonElement>(null)
  const focusNext = useRef<'review' | 'export' | 'reauth' | 'progress' | 'opener' | 'reason' | 'signin' | 'cancel' | ''>('')

  // Set on every mount, so Strict Mode's mount-unmount-mount keeps it true.
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  useEffect(() => { setJob(plan.job) }, [plan.job])

  // A refresh that changes what would be installed voids the confirmation;
  // one that withdraws it closes the review.
  useEffect(() => {
    if (!reviewing || reviewedPlan === undefined || plan.plan_id === reviewedPlan) return
    setPassphrase('')
    setConfirm('')
    setAcknowledged(false)
    setReviewedPlan(plan.plan_id)
    if (!plan.ready || !plan.plan_id) {
      setReviewing(false)
      setPlanChanged(false)
      focusNext.current = 'reason'
      return
    }
    setPlanChanged(true)
    focusNext.current = 'review'
  }, [plan.plan_id, plan.ready, reviewedPlan, reviewing])

  const running = job?.state === 'running'
  const restarting = job?.state === 'restarting'
  const reauthenticated = reauthUntil > Math.floor(Date.now() / 1000)

  useEffect(() => {
    const target = focusNext.current
    if (!target) return
    focusNext.current = ''
    if (target === 'review') reviewHeading.current?.focus()
    else if (target === 'export') exportFields.current?.querySelector<HTMLInputElement>('input[type="password"]')?.focus()
    else if (target === 'reauth') reauthField.current?.focus()
    else if (target === 'progress') progressHeading.current?.focus()
    else if (target === 'signin') signIn.current?.focus()
    else if (target === 'cancel') cancelButton.current?.focus()
    else if (target === 'reason') (reasonNote.current ?? opener.current)?.focus()
    else opener.current?.focus()
  })

  // Follow the download and backup through the owner's session. If the
  // controller stops answering, or another instance answers, the restart has
  // begun even though no poll saw "restarting".
  useEffect(() => {
    if (!running) return
    let stopped = false
    let lostSince = 0
    // Opened mid-job: the instance answering now is the one running it.
    if (!instance.current) void probe().then((p) => { if (!instance.current && p.instance) instance.current = p.instance })
    const timer = window.setInterval(() => {
      api.updates().then((next) => {
        if (stopped || !mounted.current) return
        lostSince = 0
        setReconnecting(false)
        if (next.install?.job) setJob(next.install.job)
      }).catch(async () => {
        const p = await probe()
        if (stopped || !mounted.current) return
        const toRestart = () => setJob((current) => current && current.state === 'running' && !current.cancelling
          ? { ...current, state: 'restarting', phase: 'restarting' } : current)
        // Another instance, or a version on trial (503 without an instance), means the restart began.
        if ((p.instance && instance.current && p.instance !== instance.current) || (p.status === 503 && !p.instance)) {
          setReconnecting(false)
          toRestart()
          return
        }
        if (p.instance && p.instance === instance.current && p.status !== 0 && p.status !== 503) {
          // The same controller answers: keep following the job.
          lostSince = 0
          setReconnecting(false)
          return
        }
        if (!lostSince) lostSince = Date.now()
        setReconnecting(true)
        if (Date.now() - lostSince > (plan.health_timeout_seconds + 90) * 1000) {
          // Silent for longer than the update allows: say so, and offer one short check.
          setAnswering('unknown')
          setProbeRound(1)
          setReconnecting(false)
          toRestart()
        }
      })
    }, 1000)
    return () => { stopped = true; window.clearInterval(timer) }
  }, [running, plan.health_timeout_seconds])

  // A restarted controller is a new instance (its X-OonfeeWRT-Instance
  // differs) and has signed everyone out. 503 is a version on trial; the old
  // instance still answering is not a restart. Without a recorded instance a
  // 401 is taken as the restart, since sessions live only in memory.
  useEffect(() => {
    if (!restarting) return
    let stopped = false
    // A first wait shows the waiting state; "Check again" keeps the unknown
    // state and its button in place through one short round.
    if (probeRound === 0) setAnswering('waiting')
    else setRechecking(true)
    const began = Date.now()
    const deadline = began + (probeRound === 0 ? plan.health_timeout_seconds + 90 : 20) * 1000
    if (probeRound === 0) setWaited(0)
    const tick = async () => {
      if (stopped) return
      const p = await probe()
      if (stopped || !mounted.current) return
      if (probeRound === 0) setWaited(Math.floor((Date.now() - began) / 1000))
      const restarted = p.instance && instance.current ? p.instance !== instance.current && p.status !== 503 : p.status === 401
      if (restarted) {
        // A focused "Check again" is replaced by "Sign in again"; move focus with it.
        if (probeRound > 0) focusNext.current = 'signin'
        setRechecking(false)
        setAnswering('back')
        return
      }
      if (Date.now() > deadline) { setRechecking(false); setAnswering('unknown'); return }
      window.setTimeout(() => void tick(), probeEveryMs)
    }
    void tick()
    return () => { stopped = true }
  }, [restarting, plan.health_timeout_seconds, probeRound])

  function clearSecrets() {
    setPassphrase('')
    setConfirm('')
    setAcknowledged(false)
    setReauthPassword('')
  }

  function openReview() {
    setReviewing(true)
    setReviewedPlan(plan.plan_id)
    setPlanChanged(false)
    setError('')
    focusNext.current = 'review'
  }

  function closeReview() {
    clearSecrets()
    setError('')
    setReviewing(false)
    focusNext.current = 'opener'
  }

  async function reauthenticate(event: FormEvent) {
    event.preventDefault()
    setBusy('reauth')
    setError('')
    try {
      const response = await api.reauthenticate(reauthPassword)
      setReauthUntil(response.reauthenticated_until)
      if (pendingCancel) {
        setPendingCancel(false)
        setBusy('')
        await cancel()
        return
      }
      focusNext.current = 'export'
    } catch (cause) {
      setError(errorText(cause))
    } finally {
      setReauthPassword('')
      setBusy((value) => value === 'reauth' ? '' : value)
    }
  }

  async function start(event: FormEvent) {
    event.preventDefault()
    if (!plan.plan_id || !plan.target_tag) return
    if (passphrase !== confirm) {
      setError('The two export passphrases differ.')
      return
    }
    setBusy('start')
    setError('')
    try {
      const response = await api.installUpdate({
        plan_id: plan.plan_id, tag: plan.target_tag, acknowledge_restart: acknowledged,
        export_passphrase: passphrase, confirm_export_passphrase: confirm,
      })
      // The instance that answered the 202 is the one that accepted the job.
      instance.current = currentControllerInstance()
      setJob(response.job)
      setReviewing(false)
      clearSecrets()
      focusNext.current = 'progress'
    } catch (cause) {
      if (needsReauth(cause)) {
        // Keep the form; the passphrases stay so the owner only confirms the password again.
        setReauthUntil(0)
        setError('Your password confirmation expired. Confirm your password again, then press the update button.')
        focusNext.current = 'reauth'
      } else {
        setError(errorText(cause))
        if (cause instanceof ApiError && cause.status === 409) {
          clearSecrets()
          onChanged?.()
        }
      }
    } finally {
      setBusy('')
    }
  }

  async function cancel() {
    setBusy('cancel')
    setError('')
    try {
      const response = await api.cancelUpdate()
      setJob(response.job)
    } catch (cause) {
      if (needsReauth(cause)) {
        setReauthUntil(0)
        setPendingCancel(true)
        setError('Confirm your password to cancel the update.')
        focusNext.current = 'reauth'
      } else setError(errorText(cause))
    } finally {
      setBusy('')
    }
  }

  const target = plan.target_tag
  const failed = job && (job.state === 'failed' || job.state === 'cancelled') ? job : undefined
  const progress = Math.max(0, Math.min(100, job?.progress_percent ?? 0))
  const cancelling = Boolean(job?.cancelling) || busy === 'cancel'

  const reauthForm = (intro: string, onCancel: () => void) => <form className="backup-export-form controller-self-update-form" onSubmit={reauthenticate}>
    <p>{intro}</p>
    <Field ref={reauthField} label="Current password" type="password" value={reauthPassword} autoComplete="current-password"
      disabled={busy !== ''} required onChange={(event) => setReauthPassword(event.target.value)} />
    {error && <div role="alert" className="account-inline-error">{error}</div>}
    <div className="notice-actions">
      <Button type="submit" kind="primary" disabled={busy !== '' || !reauthPassword}>{busy === 'reauth' ? 'Checking…' : 'Confirm password'}</Button>
      <Button type="button" disabled={busy !== ''} onClick={onCancel}>Cancel</Button>
    </div>
  </form>

  return <Group title="Update from here" anchor="updates-install">
    <div className="controller-self-update">
      {/* One polite region for phase changes only; failures use role="alert". */}
      <p className="visually-hidden" role="status">{running && job ? (reconnecting ? 'Reconnecting to the controller' : cancelling ? 'Cancelling the update' : phaseLabel[job.phase])
        : restarting ? (answering === 'back' ? 'A restarted controller is answering. Sign in again.' : rechecking ? 'Checking again'
          : answering === 'unknown' ? (probeRound > 0 ? 'Controller status still unknown' : '') : 'Restarting') : ''}</p>

      {plan.last && !running && !restarting && <LastOutcome last={plan.last} current={currentVersion} />}

      {restarting && job ? <div className="controller-self-update-restart" data-step={answering}>
        <h3 className="controller-self-update-heading" tabIndex={-1} ref={progressHeading}>
          {answering === 'unknown' ? 'Controller status unknown' : answering === 'back' ? 'Controller is answering' : `Restarting into ${job.tag}`}
        </h3>
        {answering === 'waiting' && <p>The download was verified and a portable backup was taken. The controller has stopped and is starting {job.tag}.
          If {job.tag} doesn't come up healthy within {minutes(plan.health_timeout_seconds)}, {currentVersion} takes over again on its own.</p>}
        {answering === 'waiting' && <div className="diagnostics-progress controller-self-update-indeterminate" role="progressbar"
          aria-label="Controller update progress" aria-valuetext="Waiting for the restarted controller to answer"><span /></div>}
        {answering === 'waiting' && <p className="controller-self-update-waited">Time waiting for the controller to answer: {waited} s.</p>}
        {answering === 'back' && <Banner tone="accent">The controller restarted and signed everyone out. Sign in again to see whether {job.tag} is running or whether {currentVersion} took over again.</Banner>}
        {answering === 'unknown' && <div role="alert"><Banner tone="warning" expanded>
          This browser stopped waiting: no restarted controller has answered. The controller decides on its own whether {job.tag} is healthy within {minutes(plan.health_timeout_seconds)}. Check that the controller service is running on its host, and read its log: it says whether {job.tag} started or {currentVersion} took over again.
        </Banner></div>}
        <div className="settings-actions">
          {answering === 'back' && <Button kind="primary" ref={signIn} onClick={() => window.location.reload()}>Sign in again</Button>}
          {answering === 'unknown' && <Button kind="primary" aria-disabled={rechecking} onClick={() => { if (!rechecking) setProbeRound((n) => n + 1) }}>{rechecking ? 'Checking…' : 'Check again'}</Button>}
        </div>
      </div> : <>
        {failed && <div role="alert" className="controller-self-update-failed">
          <Banner tone="warning" expanded>
            <strong>{failed.state === 'cancelled' ? `The update to ${failed.tag} was cancelled.` : `The update to ${failed.tag} stopped.`}</strong> {failed.error}
            {' '}The controller was not replaced or restarted.
            <Running version={currentVersion} />
            {nextStep(failed.error_code, plan.source) && <span className="controller-self-update-line">{nextStep(failed.error_code, plan.source)}</span>}
          </Banner>
        </div>}

        {running && job && <div className="diagnostics-active controller-self-update-progress">
          <div className="diagnostics-active-heading">
            <div>
              <h3 className="controller-self-update-heading" tabIndex={-1} ref={progressHeading}>Updating to {job.tag}</h3>
              <div>{reconnecting ? 'Reconnecting to the controller: it stopped answering. This screen keeps trying and shows the result.'
                : cancelling ? 'Cancelling: waiting for the controller to stop the download or backup.' : `${phaseLabel[job.phase]}: ${job.message}`}</div>
            </div>
            <Button ref={cancelButton} disabled={busy !== '' || cancelling || pendingCancel || reconnecting} onClick={() => void cancel()}>{cancelling ? 'Cancelling…' : 'Cancel update'}</Button>
          </div>
          <div className="diagnostics-progress" role="progressbar" aria-label="Controller update progress"
            aria-valuemin={0} aria-valuemax={100} aria-valuenow={progress} aria-valuetext={`${phaseLabel[job.phase]}, ${progress}%`}>
            <span style={{ width: `${progress}%` }} />
          </div>
          <p className="settings-note">The installed executable stays in place while the release is checked and the backup is written. Cancelling stops the update until the restart begins; it is done when this says the update was cancelled.</p>
          {pendingCancel && reauthForm('Confirm your password to cancel the update.', () => { setPendingCancel(false); setError(''); setReauthPassword(''); focusNext.current = 'cancel' })}
          {error && !pendingCancel && <div role="alert" className="account-inline-error">{error}</div>}
        </div>}

        {!running && <>
          {!plan.ready && plan.reason && <p className="controller-self-update-reason" role="note" tabIndex={-1} ref={reasonNote}>{plan.reason}</p>}
          <div className="settings-actions">
            <Button kind="primary" ref={opener} disabled={!plan.ready || reviewing || busy !== ''} onClick={openReview}>
              {plan.ready && target ? `Review update to ${target}` : 'Update now'}
            </Button>
          </div>
        </>}

        {error && !reviewing && !running && <div role="alert" className="account-inline-error">{error}</div>}

        {reviewing && plan.ready && target && <Notice
          component="Controller update review"
          summary={`Back up this controller, then replace ${currentVersion} with ${target} and restart.`}
          alwaysOpen
          details={<div className="controller-self-update-plan">
            <h3 className="controller-self-update-heading" tabIndex={-1} ref={reviewHeading}>Review the update to {target}</h3>
            <p className="controller-self-update-consequence"><strong>The controller restarts and signs everyone out. No router is contacted.</strong></p>
            {planChanged && <div role="alert"><Banner tone="warning">What would be installed changed while this was open. Check it again; the passphrases and the acknowledgement were cleared.</Banner></div>}
            <Row label="Running now"><code>{currentVersion}</code></Row>
            <Row label="Installs"><code>{target}</code></Row>
            <Row label="Release source"><Path value={plan.source} />{plan.source_overridden && ' (test source, not the official releases)'}</Row>
            {plan.key_fingerprint && <Row label="Signing key"><Fingerprint value={plan.key_fingerprint} /></Row>}
            {plan.executable && <Row label="Executable"><Path value={plan.executable} /></Row>}
            <ol className="controller-self-update-steps">
              <li>Refuse the release unless its manifest is signed by the key above and names {target}.</li>
              <li>Refuse the archive unless its size and SHA-256 match the signed manifest.</li>
              <li>Take a portable backup with the export passphrase below. If that fails, stop.</li>
              <li>Stop the controller, keep the old executable beside the new one, swap them and start {target}.</li>
              <li>If {target} isn't healthy within {minutes(plan.health_timeout_seconds)}, put {currentVersion} and its database back and start it again.</li>
            </ol>
          </div>}
          actions={reauthenticated ? <form ref={exportFields} className="backup-export-form controller-self-update-form" onSubmit={start}>
            <Field label="Export passphrase for the backup" type="password" value={passphrase} autoComplete="new-password"
              minLength={plan.min_export_passphrase_characters} disabled={busy !== ''} required
              onChange={(event) => setPassphrase(event.target.value)} />
            <Field label="Repeat export passphrase" type="password" value={confirm} autoComplete="new-password"
              minLength={plan.min_export_passphrase_characters} disabled={busy !== ''} required
              onChange={(event) => setConfirm(event.target.value)} />
            <label className="checkline controller-self-update-ack"><input type="checkbox" checked={acknowledged} disabled={busy !== ''}
              onChange={(event) => setAcknowledged(event.target.checked)} />
              <span>I understand the controller restarts, everyone is signed out, and the export passphrase can't be recovered.</span>
            </label>
            {error && <div role="alert" className="account-inline-error">{error}</div>}
            <div className="notice-actions">
              <Button type="submit" kind="primary" disabled={busy !== '' || !acknowledged || !passphrase || !confirm}>
                {busy === 'start' ? 'Starting…' : `Back up and update to ${target}`}
              </Button>
              <Button type="button" disabled={busy !== ''} onClick={closeReview}>Cancel</Button>
            </div>
          </form> : reauthForm(error ? '' : 'Confirm your password before updating.', closeReview)}
        />}
      </>}
    </div>
  </Group>
}
