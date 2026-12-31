import {
  createContext, useCallback, useContext, useEffect, useId, useMemo, useRef, useState,
} from 'react'
import type { ReactNode } from 'react'
import { ApiError, api } from '../lib/api'
import type { ApplyOperation, ApplyResult, DeviceFunction, PreviewResult } from '../lib/api'
import { invalidatedListeners, stagedListeners } from '../lib/stagedChanges'
import { Banner, Button, Notice, Toggle } from '../components/ui'
import { PanelHostContext } from '../components/PropertyPanel'
import { focusPageHeading } from '../lib/pageHeading'
import { Age } from '../components/Quantity'
import './ApplyFlow.css'

/**
 * The apply flow: Preview, Apply, verify and rollback, and the one place that
 * says desired state and the routers may differ.
 *
 * This is the logic that used to live inside the Network tab of Settings
 * (`NetworkSettings`), moved up so it survives leaving that screen: the apply
 * bar is on every screen and the review sheet opens from it. Nothing about
 * when Preview or Apply is possible, what must be acknowledged first, or how a
 * running operation is recovered after a reload was changed in the move; the
 * comments that explain those rules came with the code.
 */

const applyOperationStorageKey = 'oonfee_last_apply_operation'
const applyOperationPollMs = 1000
/** A fully successful apply leaves the bar after this long, or on dismissal. */
export const applyResultVisibleMs = 8000

function retainedApplyOperationID(): string {
  try {
    return localStorage.getItem(applyOperationStorageKey) ?? ''
  } catch {
    return ''
  }
}

function retainApplyOperationID(id: string) {
  try {
    localStorage.setItem(applyOperationStorageKey, id)
  } catch {
    // The durable server record is authoritative. Storage-disabled browsers
    // can still recover for as long as this screen remains open.
  }
}

function forgetApplyOperationID() {
  try {
    localStorage.removeItem(applyOperationStorageKey)
  } catch {
    // Recovery remains usable without browser storage.
  }
}

const unknownAnnouncedKey = 'oonfee_unknown_announced'
function unknownAnnounced(id: string): boolean {
  try { return localStorage.getItem(unknownAnnouncedKey) === id } catch { return false }
}
function markUnknownAnnounced(id: string) {
  try { localStorage.setItem(unknownAnnouncedKey, id) } catch { /* announced again next load, which is safe */ }
}

function newApplyOperationID(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

function applyResultMessage(res: ApplyResult): string {
  if (res.aborted) {
    return `Stopped after ${res.aborted_after}: ${
        res.devices.find((d) => d.outcome !== 'applied')?.reason ?? 'apply failed'
      }`
  }
  const applied = res.devices.filter((d) => d.outcome === 'applied')
  const changed = applied.filter((d) => (d.changes ?? 0) > 0)
  const changes = changed.reduce((sum, d) => sum + (d.changes ?? 0), 0)
  const matched = applied.length - changed.length
  const parts: string[] = []
  if (changes > 0) {
    parts.push(`${changes} change${changes === 1 ? '' : 's'} applied to ${changed.length} device${changed.length === 1 ? '' : 's'}`)
  }
  if (matched > 0) {
    parts.push(`${matched} device${matched === 1 ? '' : 's'} already matched`)
  }
  return `${parts.join('; ') || 'No device changes were applied'}.`
}

function applyWriteSummary(
  operationID: string,
  operation: ApplyOperation | null,
  recovering: boolean,
): string {
  if (!operationID) {
    return 'Nothing above has touched a device. Preview reads each one and reports what would change.'
  }
  if (operation && (operation.state === 'queued' || operation.state === 'running')) {
    return `Apply operation ${operationID} is ${operation.state}. The request was accepted and its durable status above is authoritative; do not submit another Apply.`
  }
  if (recovering || !operation) {
    return `Checking the durable status of Apply operation ${operationID}. Its recorded status is authoritative; do not submit another Apply while recovery is in progress.`
  }

  const writeState = operation.write_state ?? 'none'
  const result = operation.result ? ' The recorded result above is authoritative.' : ''
  if (writeState === 'none') {
    return `Previous Apply operation ${operationID} is ${operation.state}. Durable write state: none — no device write began.${result}`
  }
  return `Previous Apply operation ${operationID} is ${operation.state}. Durable write state: possible — a router write may have started; use the recorded device outcomes above.${result}`
}

type PreviewDevice = PreviewResult['devices'][number]
type PreviewDriverDefect = NonNullable<PreviewDevice['driver_defects']>[number]
/** What Dismiss hid from the bar: the error and the result that were showing together. */
export interface WriteState {
  kind: 'applying' | 'unsettled' | 'result' | 'staged' | 'none'
  text: string
  /** The sentence for unsent edits: it depends on whether an Apply has had a result since this page loaded. */
  stagedText: string
  /** Edits were saved that no Apply has been submitted for since, and nothing is applying or unsettled: the one case in which "Nothing has been sent" is true. */
  staged: boolean
}

export const UNSETTLED_TEXT = 'The outcome of the last Apply is not settled. Open Review before changing anything.'
export const STAGED_TEXT = 'Settings changed. Nothing has been sent to a device.'
/** Once an Apply has been submitted and has a result, edits are "not sent yet", never "nothing has been sent". */
export const STAGED_AFTER_APPLY_TEXT = 'Settings changed since the last Apply. Not sent yet.'
export const RUNNING_TEXT = 'An Apply is running.'
export const CHECKING_TEXT = 'Checking the status of the last Apply.'
export const REFRESHING_TEXT = 'Refreshing the preview…'

/**
 * What is true about writing to the routers, in one place (the bar and Settings > Site both read it):
 * applying (a request in flight, or recovery actively polling), then unsettled (an operation whose outcome needs
 * attention: recovery stopped on an error, or the outcome is unknown, whether or not it was dismissed or a Preview
 * has run since), then a result that is known, then staged edits that nothing has been submitted for since the last
 * edit, then nothing.
 */
export function deriveWriteState(input: {
  canWrite: boolean; applyInFlight: boolean; recoveringOperation: boolean; operationID: string; operation: ApplyOperation | null
  applied: string | null; resultKind: ResultKind | null; staged: boolean; hasApplied: boolean
}): WriteState {
  const { applyInFlight, recoveringOperation, operationID, operation } = input
  const stagedText = input.hasApplied ? STAGED_AFTER_APPLY_TEXT : STAGED_TEXT
  // The Apply request's own lifetime (or a recovery that is polling), not the refresh that follows a result.
  if (applyInFlight || recoveringOperation) {
    // Recovery polling a receipt that is neither queued nor running is checking, not applying.
    // No receipt yet (a reload, before the first read) is checking too: the page does not know it is running.
    const checking = !applyInFlight && (operation == null || (operation.state !== 'queued' && operation.state !== 'running'))
    return { kind: 'applying', text: checking ? CHECKING_TEXT : RUNNING_TEXT, stagedText, staged: false }
  }
  const needsAttention = Boolean(operationID && input.canWrite && (
    !operation || operation.state === 'queued' || operation.state === 'running' ||
    (operation.state === 'unknown' && operation.write_state !== 'none')
  ))
  if (needsAttention) return { kind: 'unsettled', text: UNSETTLED_TEXT, stagedText, staged: false }
  if (input.applied && input.resultKind) return { kind: 'result', text: input.applied, stagedText, staged: input.staged }
  if (input.staged) return { kind: 'staged', text: stagedText, stagedText, staged: true }
  return { kind: 'none', text: '', stagedText, staged: false }
}

/** The line Settings > Site shows under Preview changes, or ''. */
export function siteWriteLine(w: WriteState): string {
  if (w.kind === 'applying' || w.kind === 'unsettled') return w.text
  return w.staged ? w.stagedText : ''
}

export interface Dismissed { err: string; applied: string }
const noneDismissed: Dismissed = { err: '', applied: '' }
type Busy = '' | 'preview' | 'apply' | 'recover'
/** What the last result was: success leaves the bar after a while, anything else stays until dismissed. */
type ResultKind = 'success' | 'attention'

export interface ApplyFlowValue {
  preview: PreviewResult | null
  previewReviewed: boolean
  busy: Busy
  err: string
  applied: string | null
  resultKind: ResultKind | null
  ackTraversal: boolean
  ackFatal: boolean
  ackCautions: boolean
  ackPartial: boolean
  setAckPartial: (value: boolean) => void
  setAckTraversal: (value: boolean) => void
  setAckFatal: (value: boolean) => void
  setAckCautions: (value: boolean) => void
  operationID: string
  /** The bar presentation (error and result) the operator dismissed; the sheet is unaffected. */
  dismissed: Dismissed
  /** The one state the bar and Settings > Site both say: what is true about writing to the routers right now. */
  writeState: WriteState
  applyInFlight: boolean
  hasApplied: boolean
  /** An error text that is not announced again as an alert. */
  quietErr: string
  operation: ApplyOperation | null
  recoveringOperation: boolean
  /** True once a desired-state edit was saved and nothing has been sent since. */
  staged: boolean
  sheetOpen: boolean
  canWrite: boolean
  readOnlyReason: string
  siteProblems: string[]
  setSiteProblems: (problems: string[]) => void
  // Derived. `applyDisabled` is the condition Apply has always had; the
  // read-only rule is added to it, never removed from it.
  pending: number
  changedDevices: number
  traversal: PreviewDevice[]
  cautions: { device: string; caution: string }[]
  fatal: (PreviewDriverDefect & { device: string })[]
  applyDisabled: boolean
  showOperation: boolean
  operationNeedsAttention: boolean
  runPreview: () => Promise<void>
  runApply: () => Promise<void>
  /** Devices a stopped run never started, that still have changes. */
  remaining: PreviewDevice[]
  remainingDisabled: boolean
  showContinue: boolean
  remainingReason: string
  leftOut: PreviewDevice[]
  /** Applies to `remaining` only. */
  runRemaining: () => Promise<void>
  checkStatus: () => void
  stage: () => void
  /** Opens the review sheet; with no preview yet it runs one. */
  openReview: () => void
  /** Opens the review sheet and runs Preview: the "Preview changes" button wherever it is. */
  previewChanges: () => void
  closeReview: () => void
  dismissResult: () => void
}

const ApplyFlowContext = createContext<ApplyFlowValue | null>(null)

/** The flow, or null where there is none (a screen rendered on its own). */
export function useApplyFlowOptional(): ApplyFlowValue | null {
  return useContext(ApplyFlowContext)
}

export function useApplyFlow(): ApplyFlowValue {
  const flow = useContext(ApplyFlowContext)
  if (!flow) throw new Error('useApplyFlow needs an ApplyFlowProvider')
  return flow
}

function stoppedRunOf(result: ApplyResult) {
  return {
    remaining: (result.remaining ?? []).map((d) => d.device_id),
    stoppedAt: result.aborted ? result.devices[result.devices.length - 1]?.device_id : undefined,
  }
}

export function ApplyFlowProvider({
  canWrite = true,
  readOnlyReason = '',
  children,
}: {
  canWrite?: boolean
  readOnlyReason?: string
  children: ReactNode
}) {
  const [preview, setPreview] = useState<PreviewResult | null>(null)
  const [reviewedPreview, setReviewedPreview] = useState<PreviewResult | null>(null)
  const previewGeneration = useRef(0)
  const [busy, setBusy] = useState<Busy>('')
  const [err, setErr] = useState('')
  const [applied, setApplied] = useState<string | null>(null)
  const [resultKind, setResultKind] = useState<ResultKind | null>(null)
  const [ackTraversal, setAckTraversal] = useState(false)
  const [ackFatal, setAckFatal] = useState(false)
  const [ackCautions, setAckCautions] = useState(false)
  const [ackPartial, setAckPartial] = useState(false)
  // What a stopped run left: the devices it did not write, and the one it stopped at.
  const [stoppedRun, setStoppedRun] = useState<{ remaining: number[]; stoppedAt?: number }>({ remaining: [] })
  const [operationID, setOperationID] = useState(retainedApplyOperationID)
  const [operation, setOperation] = useState<ApplyOperation | null>(null)
  const [recoveringOperation, setRecoveringOperation] = useState(
    () => canWrite && retainedApplyOperationID() !== '',
  )
  const [staged, setStaged] = useState(false)
  // The Apply request's own lifetime; `busy === 'apply'` also covers the refresh after it.
  const [applyInFlight, setApplyInFlight] = useState(false)
  // An Apply has had a result (or a possible write) since this page loaded.
  const [hasApplied, setHasApplied] = useState(false)
  // Edits saved so far, and the count when the last Apply was submitted: an older Apply never clears newer edits.
  const editGeneration = useRef(0)
  const applyEditGeneration = useRef(0)
  const continuationGeneration = useRef(0)
  const applyContinuationGeneration = useRef(0)
  const [sheetOpen, setSheetOpen] = useState(false)
  // A refreshed plan needs to be shown again, even if the server reuses its token.
  useEffect(() => {
    if (sheetOpen) setReviewedPreview(preview)
  }, [sheetOpen, preview])
  const [siteProblems, setSiteProblems] = useState<string[]>([])
  // The bar message the operator dismissed. Only the bar hides it: the sheet still shows the error or result.
  const [dismissed, setDismissed] = useState<Dismissed>(noneDismissed)
  // The unknown-outcome text that was already announced as an alert in an earlier page load.
  const [quietErr, setQuietErr] = useState('')

  const clearAcknowledgements = () => {
    setAckTraversal(false)
    setAckFatal(false)
    setAckCautions(false)
    setAckPartial(false)
  }

  // Any desired-state write invalidates the whole fleet preview. Apply must
  // never remain enabled beside a plan computed before a network, DHCP, WLAN,
  // mesh, group, uplink, override, zone or policy edit.
  const stage = useCallback(() => {
    previewGeneration.current += 1
    setPreview(null)
    setBusy((current) => current === 'preview' ? '' : current)
    setApplied(null)
    setResultKind(null)
    setAckTraversal(false)
    setAckFatal(false)
    setAckCautions(false)
    setAckPartial(false)
    setStoppedRun({ remaining: [] })
    continuationGeneration.current += 1
    editGeneration.current += 1
    setStaged(true)
  }, [])

  // A change to the fleet that is not an edit (adopt, un-adopt, restore): the preview and consent go, nothing is staged.
  const invalidate = useCallback(() => {
    continuationGeneration.current += 1
    setStoppedRun({ remaining: [] })
    previewGeneration.current += 1
    setPreview(null)
    setBusy((current) => current === 'preview' ? '' : current)
    setAckTraversal(false)
    setAckFatal(false)
    setAckCautions(false)
    setAckPartial(false)
  }, [])

  useEffect(() => {
    stagedListeners.add(stage)
    invalidatedListeners.add(invalidate)
    return () => { stagedListeners.delete(stage); invalidatedListeners.delete(invalidate) }
  }, [stage, invalidate])

  useEffect(() => {
    if (!recoveringOperation || !operationID) return
    let stopped = false
    let timer = 0
    const poll = async () => {
      setBusy('recover')
      try {
        const found = await api.applyOperation(operationID)
        if (stopped) return
        setOperation(found)
        if (found.state === 'queued' || found.state === 'running') {
          timer = window.setTimeout(poll, applyOperationPollMs)
          return
        }
        if (found.state !== 'unknown') forgetApplyOperationID()
        setRecoveringOperation(false)
        setBusy('')
        setPreview(null)
        setAckTraversal(false)
        setAckFatal(false)
        setAckCautions(false)
        setAckPartial(false)
        // A recovered Apply covers the edits that preceded its submission, not edits saved since.
        const covers = () => { setHasApplied(true); if (editGeneration.current === applyEditGeneration.current) setStaged(false) }
        if (found.result) {
          if (continuationGeneration.current === applyContinuationGeneration.current) setStoppedRun(stoppedRunOf(found.result))
          covers()
          setApplied(`Previous result: ${applyResultMessage(found.result)}`)
          setResultKind(found.result.aborted || found.state !== 'completed' ? 'attention' : 'success')
        } else if (found.state === 'failed' && found.write_state === 'possible') {
          // A write may have started and no result was recorded: say so, and do not call the edits unsent.
          covers()
          setApplied(`Previous Apply operation ${operationID} failed after a router write may have started; use the recorded device outcomes in Review.`)
          setResultKind('attention')
        } else {
          setApplied(null)
          setResultKind(null)
        }
        if (found.state === 'unknown') {
          const text = found.write_state === 'none'
            ? `${found.error ?? 'This Apply was interrupted.'} No device write began. Preview again before applying.`
            : `${found.error ?? 'The controller restarted before this Apply finished.'} ` +
              `The outcome of operation ${operationID} is unknown; inspect the devices and audit log, then Preview again.`
          setErr(text)
          // Announced as an alert the first time only; a later load shows it as a status.
          if (unknownAnnounced(operationID)) setQuietErr(text)
          else markUnknownAnnounced(operationID)
        } else if (found.error) {
          setErr(found.error)
        } else {
          setErr('')
        }
      } catch (e) {
        if (stopped) return
        if (e instanceof ApiError && e.status === 404) {
          forgetApplyOperationID()
          setOperationID('')
          setOperation(null)
          setRecoveringOperation(false)
          setBusy('')
          setErr('')
          setApplied('Cleared a saved Apply reference that does not exist on this controller.')
          setResultKind('attention')
          return
        }
        const message = e instanceof Error ? e.message : String(e)
        setRecoveringOperation(false)
        setBusy('')
        setErr(
          `Could not recover Apply operation ${operationID}: ${message}. ` +
          'Keep this operation ID and use Check status before retrying.',
        )
      }
    }
    void poll()
    return () => {
      stopped = true
      window.clearTimeout(timer)
    }
  }, [operationID, recoveringOperation])

  const runPreview = useCallback(async () => {
    const generation = ++previewGeneration.current
    setDismissed(noneDismissed)
    setBusy('preview')
    setPreview(null)
    setApplied(null)
    setResultKind(null)
    // Every preview re-earns both acknowledgements.
    //
    // They used to persist. Tick "apply the network changes", edit the site,
    // preview again, and Apply was enabled for a DIFFERENT set of changes that
    // nobody had acknowledged — consent to one plan silently carried to the
    // next. The screen is careful that a stale preview never sits beside an
    // enabled Apply; a stale acknowledgement is the same defect one level down.
    clearAcknowledgements()
    try {
      const next = await api.preview()
      if (generation !== previewGeneration.current) return
      setPreview(next)
      setErr('')
      // A preview that finds nothing to send, and nothing wrong, means desired
      // state matches the routers: nothing is waiting any more.
      if (next.devices.reduce((n, d) => n + d.changes.length, 0) === 0 && !(next.site_errors?.length)) {
        setStaged(false)
      }
    } catch (e) {
      if (generation !== previewGeneration.current) return
      setPreview(null)
      setErr(e instanceof Error ? e.message : String(e))
    } finally {
      if (generation === previewGeneration.current) {
        setBusy((current) => current === 'preview' ? '' : current)
      }
    }
  }, [])

  const submitApply = useCallback(async (only: number[] = []) => {
    if (!preview || (!sheetOpen && preview !== reviewedPreview) || (only.length > 0 && !ackPartial)) return
    setDismissed(noneDismissed)
    setBusy('apply')
    setApplyInFlight(true)
    applyEditGeneration.current = editGeneration.current
    applyContinuationGeneration.current = continuationGeneration.current
    const operationID = newApplyOperationID()
    const createdAt = Math.floor(Date.now() / 1000)
    retainApplyOperationID(operationID)
    setOperationID(operationID)
    setOperation({
      operation_id: operationID, state: 'queued', created_at: createdAt, devices: [],
    })
    setRecoveringOperation(false)
    let resultMessage = ''
    try {
      const res = await api.applySite({
        operation_id: operationID,
        preview_token: preview.preview_token,
        acknowledge_traversal: ackTraversal,
        acknowledge_driver_risk: ackFatal,
        acknowledge_cautions: ackCautions,
        ...(only.length > 0 ? { device_ids: only, acknowledge_partial_fleet: ackPartial } : {}),
      })
      setApplyInFlight(false)
      if (continuationGeneration.current === applyContinuationGeneration.current) setStoppedRun(stoppedRunOf(res))
      resultMessage = applyResultMessage(res)
      setOperation({
        operation_id: res.operation_id ?? operationID,
        state: res.aborted ? 'failed' : 'completed',
        created_at: createdAt,
        finished_at: Math.floor(Date.now() / 1000),
        result: res,
        write_state: res.devices.some((d) => (d.changes ?? 0) > 0) ? 'possible' : 'none',
        devices: [],
      })
      forgetApplyOperationID()
      setApplied(resultMessage)
      setResultKind(res.aborted ? 'attention' : 'success')
      // An Apply that returned a result covers the edits saved before it was submitted, not newer ones.
      setHasApplied(true)
      if (editGeneration.current === applyEditGeneration.current) setStaged(false)
    } catch (e) {
      setApplyInFlight(false)
      const message = e instanceof Error ? e.message : String(e)
      previewGeneration.current += 1
      setPreview(null)
      setAckTraversal(false)
      setAckFatal(false)
      setAckCautions(false)
      setAckPartial(false)
      setApplied(null)
      setResultKind(null)
      if (e instanceof ApiError && e.writeState === 'none') {
        setOperation({
          operation_id: operationID,
          state: 'failed',
          created_at: createdAt,
          finished_at: Math.floor(Date.now() / 1000),
          error: message,
          write_state: 'none',
          devices: [],
        })
        setErr(message)
        setBusy('')
      } else {
        setErr(
          `The Apply response was lost or incomplete. Recovering operation ${operationID}; do not retry it.`,
        )
        setBusy('recover')
        setRecoveringOperation(true)
      }
      return
    }

    // A completed or partially aborted run invalidates both the preview and
    // consent attached to it. Refresh separately: a failed read after a
    // successful write must never be misreported as a failed/no-write apply.
    setPreview(null)
    setAckTraversal(false)
    setAckFatal(false)
    setAckCautions(false)
    setAckPartial(false)
    const generation = ++previewGeneration.current
    try {
      const next = await api.preview()
      if (generation !== previewGeneration.current) return
      setPreview(next)
      setErr('')
      if (next.devices.reduce((n, d) => n + d.changes.length, 0) === 0 && !(next.site_errors?.length)) {
        setStaged(false)
      }
    } catch (e) {
      if (generation !== previewGeneration.current) return
      const message = e instanceof Error ? e.message : String(e)
      setErr(
        `${resultMessage} Refresh failed: ${message}. ` +
        'Preview again before applying anything else.',
      )
    } finally {
      setBusy((current) => current === 'apply' ? '' : current)
    }
  }, [preview, reviewedPreview, sheetOpen, ackTraversal, ackFatal, ackCautions, ackPartial])

  const checkStatus = useCallback(() => { setDismissed(noneDismissed); setRecoveringOperation(true) }, [])
  const closeReview = useCallback(() => setSheetOpen(false), [])
  const dismissResult = useCallback(() => {
    // Hides this one message from the bar and nothing else: the error or result, and the "do not retry" text with
    // it, stays in the review sheet, and a later, different message shows again.
    setDismissed({ err, applied: applied ?? '' })
  }, [err, applied])

  const openReview = useCallback(() => {
    setSheetOpen(true)
    if (canWrite && !preview && busy === '' && !operationID) void runPreview()
  }, [busy, canWrite, operationID, preview, runPreview])

  // The configuration problems that block Apply are read here, where the sheet lives, so they are present and
  // current when Review is opened from Policy or Clients without Settings ever having been open.
  useEffect(() => {
    if (!sheetOpen) return
    let stopped = false
    void Promise.resolve().then(() => api.site()).then((site) => {
      if (!stopped && site && Array.isArray(site.problems)) setSiteProblems(site.problems)
    }).catch(() => {})
    return () => { stopped = true }
  }, [sheetOpen, preview])

  const previewChanges = useCallback(() => {
    setSheetOpen(true)
    void runPreview()
  }, [runPreview])

  // Let the bar expire, but keep the result while the operator is reading Review.
  useEffect(() => {
    if (sheetOpen || resultKind !== 'success' || !applied) return
    const timer = window.setTimeout(() => {
      setApplied(null)
      setResultKind(null)
    }, applyResultVisibleMs)
    return () => window.clearTimeout(timer)
  }, [sheetOpen, resultKind, applied])

  const value = useMemo<ApplyFlowValue>(() => {
    const pending = preview?.devices.reduce((n, d) => n + d.changes.length, 0) ?? 0
    const changedDevices = preview?.devices.filter((d) => d.changes.length > 0).length ?? 0
    const operationNeedsAttention = Boolean(
      recoveringOperation || !operation ||
      operation.state === 'queued' || operation.state === 'running' || operation.state === 'unknown',
    )
    const showOperation = Boolean(operationID && (operationNeedsAttention || !preview))
    const traversal = preview?.devices.filter((d) => d.touches_traversal) ?? []
    const cautions =
      preview?.devices.flatMap((d) =>
        (d.cautions ?? []).map((caution) => ({ device: d.name, caution })),
      ) ?? []

    // Defects that this change ASKS FOR, and that kill the radio.
    //
    // Filtered on both halves, and both matter. `wlan` is set only when a WLAN's
    // configuration triggers the defect — the operator chose something the driver
    // cannot do. A defect with no `wlan` is a property of the hardware that no
    // configuration causes and none can avoid, and gating on those would demand a
    // tick before every apply to that device forever, which is the cry-wolf
    // failure that makes a warning worth ignoring on the day it matters.
    //
    // Severity is the other half. The screen already stops for `touches_traversal`
    // — editing the path the controller reaches a device through — and reassures
    // the reader that a rollback restores it within 90 seconds. That is true
    // there and FALSE here: a dead radio cannot be reached to confirm or revert,
    // and the firmware stays dead until somebody physically power-cycles the box
    // (STATUS §5an, measured). So the lesser, recoverable hazard asked for an
    // acknowledgement and the greater, unrecoverable one asked for nothing.
    const fatal =
      preview?.devices.flatMap((d) =>
        (d.driver_defects ?? [])
          .filter((f) => f.wlan && f.severity === 'radio-death')
          .map((f) => ({ device: d.name, ...f })),
      ) ?? []

    const disabledFor = (devices: PreviewDevice[]) =>
      busy !== '' ||
      !preview ||
      (!sheetOpen && preview !== reviewedPreview) ||
      devices.every((d) => d.changes.length === 0) ||
      (preview.site_errors?.length ?? 0) > 0 ||
      devices.some((d) => Boolean(d.error)) ||
      devices.some((d) => d.blocked) ||
      (traversal.length > 0 && !ackTraversal) ||
      (cautions.length > 0 && !ackCautions) ||
      (fatal.length > 0 && !ackFatal) ||
      !canWrite
    const applyDisabled = disabledFor(preview?.devices ?? [])
    const remaining = preview?.devices.filter((d) => stoppedRun.remaining.includes(d.device_id) && d.changes.length > 0) ?? []
    const leftOut = preview?.devices.filter((d) => !remaining.includes(d) &&
      (d.changes.length > 0 || d.error || d.blocked || d.device_id === stoppedRun.stoppedAt)) ?? []
    // A full Apply would stop at the same device again, also when that device has nothing left to change.
    const showContinue = remaining.length > 0 && (remaining.length < changedDevices || applyDisabled ||
      (stoppedRun.stoppedAt != null && !stoppedRun.remaining.includes(stoppedRun.stoppedAt)))
    const remainingReason = disabledFor(remaining)
      ? !canWrite ? readOnlyReason || 'This session cannot write to devices.'
        : busy !== '' ? 'Wait for the current request to finish.'
        : !sheetOpen && preview !== reviewedPreview ? 'Open Review first: this plan has not been shown.'
        : (preview?.site_errors?.length ?? 0) > 0 || remaining.some((d) => d.error || d.blocked)
          ? 'Resolve the problems for the remaining devices first.'
          : 'Acknowledge the notices above first.'
      : !ackPartial ? 'Agree to apply only to the named devices first.' : ''
    const remainingDisabled = disabledFor(remaining) || !ackPartial
    const runApply = () => submitApply()
    const runRemaining = () => submitApply(remaining.map((d) => d.device_id))
    const writeState = deriveWriteState({ canWrite, applyInFlight, hasApplied, recoveringOperation, operationID, operation, applied, resultKind, staged })
    return {
      writeState, applyInFlight, hasApplied,
      preview, previewReviewed: preview != null && (sheetOpen || preview === reviewedPreview), busy, err, applied, resultKind,
      ackTraversal, ackFatal, ackCautions, ackPartial, setAckPartial, setAckTraversal, setAckFatal, setAckCautions,
      operationID, dismissed, quietErr, operation, recoveringOperation, staged, sheetOpen, canWrite, readOnlyReason,
      siteProblems, setSiteProblems,
      pending, changedDevices, traversal, cautions, fatal, applyDisabled, showOperation, operationNeedsAttention,
      remaining, remainingDisabled, showContinue, remainingReason, leftOut, runRemaining,
      runPreview, runApply, checkStatus, stage, openReview, previewChanges, closeReview, dismissResult,
    }
  }, [
    preview, reviewedPreview, busy, err, applied, resultKind, ackTraversal, ackFatal, ackCautions, ackPartial, stoppedRun, operationID, operation, applyInFlight, hasApplied,
    recoveringOperation, staged, sheetOpen, canWrite, readOnlyReason, siteProblems, dismissed, quietErr, applyInFlight, hasApplied,
    runPreview, submitApply, checkStatus, stage, openReview, previewChanges, closeReview, dismissResult,
  ])

  return <ApplyFlowContext.Provider value={value}>{children}</ApplyFlowContext.Provider>
}

/** The bar and the sheet, rendered once by whoever owns the shell. */
export function ApplyHost() {
  const flow = useApplyFlow()
  // While the sheet is open it is the one surface: it carries the same status and the same controls.
  return flow.sheetOpen ? <ReviewSheet /> : <ApplyBar />
}

// ---------------------------------------------------------------------------
// The apply bar

function plural(count: number, noun: string) {
  return `${count} ${noun}${count === 1 ? '' : 's'}`
}

/** What the bar says, in priority order, or null when nothing is waiting. */
export function barStatus(flow: ApplyFlowValue): {
  kind: 'progress' | 'error' | 'result' | 'preview' | 'problem' | 'staged' | 'unresolved'
  tone: 'neutral' | 'warning' | 'critical' | 'good'
  text: string
} | null {
  const { preview, operation, operationID, recoveringOperation, busy, err, applied, resultKind, dismissed, writeState } = flow
  // Progress is only an Apply in flight or a recovery that is actively polling; a stopped recovery is not progress,
  // whatever receipt it last read.
  if (writeState.kind === 'applying') {
    const devices = [...(operation?.devices ?? [])].sort((a, b) => a.ordinal - b.ordinal)
    const index = devices.findIndex((d) => d.state === 'applying')
    if (recoveringOperation && !(operation?.state === 'running')) {
      return { kind: 'progress', tone: 'neutral', text: `Checking the durable status of Apply operation ${operationID}. Do not submit another Apply.` }
    }
    if (index >= 0) {
      return { kind: 'progress', tone: 'neutral', text: `Applying to ${devices[index].device_name} (${index + 1} of ${devices.length}). Rollback armed.` }
    }
    if (operation?.state === 'running' || flow.applyInFlight) {
      return { kind: 'progress', tone: 'neutral', text: 'Applying. Rollback armed.' }
    }
    void busy
    return { kind: 'progress', tone: 'neutral', text: 'Apply sent. Waiting for the controller to start it. Do not submit another Apply.' }
  }
  if (writeState.kind === 'unsettled') {
    if (err && err !== dismissed.err) return { kind: 'error', tone: 'critical', text: err }
    return { kind: 'unresolved', tone: 'warning', text: writeState.text }
  }
  if (err && err !== dismissed.err) return { kind: 'error', tone: 'critical', text: err }
  if (applied && resultKind && applied !== dismissed.applied) {
    return { kind: 'result', tone: resultKind === 'success' ? 'good' : 'warning', text: applied }
  }
  if (preview) {
    const problem = (preview.site_errors?.length ?? 0) > 0 ||
      preview.devices.some((d) => Boolean(d.error) || d.blocked)
    if (problem) return { kind: 'problem', tone: 'critical', text: 'Preview found problems that block Apply.' }
    if (flow.pending > 0) {
      return {
        kind: 'preview', tone: 'neutral',
        text: `${plural(flow.pending, 'change')} on ${plural(flow.changedDevices, 'device')}`,
      }
    }
  }
  if (writeState.staged) return { kind: 'staged', tone: 'neutral', text: writeState.stagedText }
  return null
}

/** Why Apply is not available, in one line, or '' when it is. */
export function applyReason(flow: ApplyFlowValue, where: 'bar' | 'sheet' = 'bar'): string {
  if (!flow.canWrite) return flow.readOnlyReason
  if (flow.writeState.kind === 'applying') return flow.writeState.text === CHECKING_TEXT ? CHECKING_TEXT : 'An Apply is in progress.'
  if (flow.busy === 'apply') return REFRESHING_TEXT
  if (flow.busy === 'preview') return 'Preview is running.'
  if (!flow.preview) return 'Preview first: Apply works on a plan you have read.'
  if (!flow.previewReviewed) return 'Open Review first: this plan has not been shown.'
  if (flow.pending === 0) return 'Nothing to apply.'
  if ((flow.preview.site_errors?.length ?? 0) > 0 || flow.preview.devices.some((d) => Boolean(d.error) || d.blocked)) {
    const blocked = where === 'sheet' ? 'Blocked: see the problems above.' : 'Blocked: see the problems in Review.'
    return blocked + (flow.showContinue ? ' The remaining devices can continue after review and agreement.' : '')
  }
  if ((flow.traversal.length > 0 && !flow.ackTraversal) ||
    (flow.cautions.length > 0 && !flow.ackCautions) ||
    (flow.fatal.length > 0 && !flow.ackFatal)) {
    return where === 'sheet' ? 'Acknowledge the notices above first.' : 'Acknowledge the notices in Review first.'
  }
  return ''
}

export function ApplyBar() {
  const flow = useApplyFlow()
  const status = barStatus(flow)
  const reasonID = useId()
  const inProgress = status?.kind === 'progress'
  const reason = applyReason(flow)
  const canDismiss = status?.kind === 'result' || status?.kind === 'error'
  // Only an unknown outcome that was already announced in an earlier load stays quiet; every other error is an alert.
  const alert = status?.kind === 'error' && status.text !== flow.quietErr
  // The review sheet replaces the bar, so a dialog open beside the bar is a property panel or another sheet: the bar
  // is behind it and out of reach like the rest of the page.
  const { modal } = useContext(PanelHostContext)
  return (
    <div className="apply-bar" data-empty={status ? undefined : 'true'} data-kind={status?.kind} data-tone={status?.tone}
      role={status ? 'region' : undefined} aria-label={status ? 'Router changes' : undefined} inert={modal || undefined}>
      {/* The live region is in the page before there is anything to say, so the first message is announced. A new error
          (a lost response, a refused apply) is an alert; an unknown outcome already shown is only status. */}
      <div className="apply-bar-text" role={alert ? 'alert' : 'status'} aria-live={alert ? undefined : 'polite'}>
        {status && <>
          <span className="apply-bar-dot" aria-hidden="true" />
          <span className="apply-bar-message">{status.text}</span>
          {/* After a result the refresh is still running: say so beside the result, whatever the buttons do. */}
          {!inProgress && flow.busy === 'apply' && !flow.applyInFlight && (status.kind === 'result' || status.kind === 'error') && (
            <span className="apply-bar-reason">{REFRESHING_TEXT}</span>
          )}
          {!inProgress && reason && status.kind !== 'result' && status.kind !== 'error' && status.kind !== 'unresolved' && (
            <span className="apply-bar-reason" id={reasonID}>{reason}</span>
          )}
        </>}
      </div>
      {status && <div className="apply-bar-actions">
        {inProgress ? (
          <>
            <Button onClick={flow.openReview}>Details</Button>
            {!flow.recoveringOperation && (
              <Button onClick={flow.checkStatus} disabled={flow.busy !== ''}>Check status</Button>
            )}
          </>
        ) : (
          <>
            {canDismiss && <Button onClick={flow.dismissResult}>Dismiss</Button>}
            {(flow.operationID && (flow.operation?.state === 'unknown' || status.kind === 'error' || status.kind === 'unresolved')) && !flow.recoveringOperation && (
              <Button onClick={flow.checkStatus} disabled={flow.busy !== ''}>Check status</Button>
            )}
            <Button onClick={flow.openReview}>Review</Button>
            {(status.kind === 'preview' || status.kind === 'problem' || status.kind === 'staged') && (
              <>
                <Button onClick={flow.previewChanges} disabled={flow.busy !== '' || !flow.canWrite}>
                  {flow.busy === 'preview' ? 'Checking every device…' : 'Preview changes'}
                </Button>
                <Button
                  kind="primary"
                  disabled={flow.applyDisabled}
                  aria-describedby={flow.applyDisabled && reason ? reasonID : undefined}
                  onClick={flow.runApply}
                >
                  {flow.writeState.kind === 'applying' && flow.applyInFlight ? 'Applying…' : `Apply${flow.pending ? ` (${flow.pending})` : ''}`}
                </Button>
              </>
            )}
          </>
        )}
      </div>}
    </div>
  )
}

// ---------------------------------------------------------------------------
// The review sheet

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), ' +
  'textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

/**
 * Preview and Apply, with everything that must be read or acknowledged before
 * Apply. 720 px from the right (full screen below 1024 px), modal. Every
 * blocking problem and every acknowledgement is drawn in place, in full, above
 * the Apply button: nothing in it is collapsed or moved into a popover.
 */
export function ReviewSheet() {
  const flow = useApplyFlow()
  const { setModal } = useContext(PanelHostContext)
  const ref = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const titleID = useId()
  const remainingReasonID = useId()
  const close = useRef(flow.closeReview)
  close.current = flow.closeReview

  useEffect(() => {
    const panel = ref.current
    const candidate = document.activeElement as HTMLElement | null
    const previous = candidate && candidate !== document.body && typeof candidate.focus === 'function' ? candidate : null
    const previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    setModal(true)
    const focusable = () => Array.from(panel?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [])
      .filter((el) => !el.hidden && el.getAttribute('aria-hidden') !== 'true')
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || panel?.closest('[inert]')) return
      if (e.key === 'Escape') {
        e.preventDefault()
        close.current()
        return
      }
      if (e.key !== 'Tab') return
      const items = focusable()
      if (items.length === 0) {
        e.preventDefault()
        panel?.focus()
        return
      }
      const first = items[0]
      const last = items[items.length - 1]
      const active = document.activeElement
      if (e.shiftKey && (active === first || active === heading.current || !panel?.contains(active))) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && (active === last || !panel?.contains(active))) {
        e.preventDefault()
        first.focus()
      }
    }
    window.addEventListener('keydown', onKey)
    heading.current?.focus({ preventScroll: true })
    // A docked property panel beside the content is outside this dialog too: it is out of reach while the sheet is open.
    const slot = document.querySelector<HTMLElement>('.app-panel-slot')
    const slotWasInert = slot?.hasAttribute('inert') ?? false
    slot?.setAttribute('inert', '')
    // The top bar is outside the dialog too.
    const topbar = document.querySelector<HTMLElement>('.app-topbar')
    const topbarWasInert = topbar?.hasAttribute('inert') ?? false
    topbar?.setAttribute('inert', '')
    const openerLabel = previous?.textContent?.trim() ?? ''
    return () => {
      window.removeEventListener('keydown', onKey)
      document.body.style.overflow = previousOverflow
      if (!slotWasInert) slot?.removeAttribute('inert')
      if (!topbarWasInert) topbar?.removeAttribute('inert')
      setModal(false)
      // Back to what opened the sheet. Opened from the bar, that button has gone (the bar is replaced by the
      // sheet while it is open), so its twin in the redrawn bar takes focus, else the page heading. The content is
      // inert until the shell renders again, a frame later, so this is tried over a few frames.
      const back = (frames: number) => {
        if (previous?.isConnected) previous.focus({ preventScroll: true })
        else {
          const twin = Array.from(document.querySelectorAll<HTMLElement>('.apply-bar button'))
            .find((button) => button.textContent?.trim() === openerLabel) ?? document.querySelector<HTMLElement>('.apply-bar button')
          if (twin) twin.focus({ preventScroll: true })
          else if (frames === 0) focusPageHeading()
        }
        if (frames > 0 && (document.activeElement === null || document.activeElement === document.body)) {
          requestAnimationFrame(() => back(frames - 1))
        }
      }
      back(10)
    }
  }, [setModal])

  const {
    preview, busy, err, applied, resultKind, operationID, operation, recoveringOperation, showOperation,
    operationNeedsAttention, traversal, cautions, fatal, siteProblems, canWrite, readOnlyReason,
  } = flow
  const reason = applyReason(flow, 'sheet')
  const reasonID = useId()
  const hasAcknowledgements = traversal.length > 0 || cautions.length > 0 || fatal.length > 0

  return (
    <>
      <div className="review-sheet-scrim" aria-hidden="true" data-review-scrim onMouseDown={() => close.current()} />
      <div
        ref={ref}
        className="review-sheet"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleID}
        tabIndex={-1}
      >
        <div className="review-sheet-header">
          <h2 ref={heading} id={titleID} className="review-sheet-title" tabIndex={-1}>Review changes</h2>
          <button type="button" className="review-sheet-close" aria-label="Close" onClick={flow.closeReview}>
            <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5"
              strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false"><path d="m4 4 8 8m0-8-8 8" /></svg>
          </button>
        </div>
        <div className="review-sheet-body">
          {err && <div role="alert"><Banner tone="critical" expanded>{err}</Banner></div>}
          {applied && <div className="review-sheet-result" role="status">{applied}</div>}
          {applied && (operation?.result?.devices?.length ?? 0) > 0 && (
            <ul className="review-list review-result-devices" aria-label="Result per device">
              {operation!.result!.devices.map((device) => (
                <li key={`${device.device_id}-${device.name}`}>
                  <strong>{device.name}</strong> — {device.outcome}
                  {device.router_outcome && device.router_outcome !== device.outcome && ` · router: ${device.router_outcome}`}
                  {device.reason && ` · ${device.reason}`}
                </li>
              ))}
            </ul>
          )}
          {siteProblems.length > 0 && (
            <div role="alert">
              <Notice
                tone="warning"
                component="Configuration readiness"
                alwaysOpen
                summary={`${siteProblems.length} configuration problem${siteProblems.length === 1 ? '' : 's'} block Apply.`}
                closedLabel="More information about configuration problems"
                openLabel="Hide configuration problems"
                details={<ul className="review-list">
                  {siteProblems.map((p) => <li key={p}>{p}</li>)}
                </ul>}
              />
            </div>
          )}
          {!canWrite && <p className="review-sheet-readonly">{readOnlyReason}</p>}
          {showOperation && (
            <div className="review-operation" role="status" aria-live="polite">
              <strong>{operationNeedsAttention ? 'Apply operation' : 'Previous Apply operation'}</strong>
              <code>{operationID}</code>
              <span>
                {recoveringOperation
                  ? 'checking status…'
                  : operation?.state ?? 'request sent'}
              </span>
              {!recoveringOperation && (
                <Button onClick={flow.checkStatus} disabled={busy !== ''}>
                  Check status
                </Button>
              )}
              {(operation?.devices?.length ?? 0) > 0 && (
                <ul className="review-list review-operation-devices">
                  {operation!.devices.map((device) => (
                    <li key={`${device.ordinal}-${device.device_mac}`}>
                      <strong>{device.device_name}</strong> — {device.state}
                      {device.router_outcome && ` · router: ${device.router_outcome}`}
                      {device.outcome && device.outcome !== device.router_outcome &&
                        ` · controller: ${device.outcome}`}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
          {busy === 'preview' && !preview && <p className="review-sheet-note" role="status">Checking every device…</p>}
          {!preview && busy !== 'preview' && !err && !showOperation && !applied && (
            <p className="review-sheet-note">
              Nothing has been read from a device yet. Preview reads each one and reports what would change.
            </p>
          )}
          {preview && <Preview p={preview} />}
          {hasAcknowledgements && <h3 className="review-section-title">Before you apply</h3>}
          {/* IMPLEMENTATION §6's traversal acknowledgment. The rollback protects
              this change like any other — that is what applying with one armed is
              for — but an operator should be told they are editing the road
              before driving down it. */}
          {traversal.length > 0 && (
            <Notice
              tone="warning"
              component="Management path"
              alwaysOpen
              summary={(
                <span>
                  <strong>{traversal.map((d) => d.name).join(', ')}</strong>{' '}
                  may become temporarily unreachable while this change edits the
                  network or firewall path the controller uses to reach{' '}
                  {traversal.length === 1 ? 'it' : 'them'}. An armed rollback
                  restores {traversal.length === 1 ? 'it' : 'them'} to{' '}
                  {traversal.length === 1 ? 'its' : 'their'} prior configuration
                  if {traversal.length === 1 ? 'it does' : 'they do'} not return.
                </span>
              )}
              closedLabel="More information about management-path rollback"
              openLabel="Hide management-path rollback information"
              details={(
                <div>
                It is applied with a rollback armed, so a device that comes back
                unreachable restores itself within 90 seconds. You should still
                know before, not after.
                </div>
              )}
              actions={<Toggle
                label="I understand — apply the network changes"
                on={flow.ackTraversal}
                onChange={flow.setAckTraversal}
              />}
            />
          )}

          {cautions.length > 0 && (
            <Banner tone="warning" expanded>
              <div>
                This plan has behavior that the controller cannot make safe by
                itself. Review it before writing to the fleet.
              </div>
              <ul className="review-list">
                {cautions.map((item, i) => (
                  <li key={`${item.device}-${i}`}>
                    <strong>{item.device}</strong> — {item.caution}
                  </li>
                ))}
              </ul>
              <Toggle
                label="I reviewed these cautions and want to apply"
                on={flow.ackCautions}
                onChange={flow.setAckCautions}
              />
            </Banner>
          )}

          {/* The one hazard on this screen a rollback cannot undo. */}
          {fatal.length > 0 && (
            <Notice
              tone="critical"
              component="Driver risk"
              defaultOpen
              alwaysOpen
              summary={(
                <span>
                  <strong>The rollback does not cover this.</strong>{' '}
                This change asks{' '}
                <strong>
                  {[...new Set(fatal.map((f) => f.device))].join(', ')}
                </strong>{' '}
                to do something its wireless driver is known to get wrong badly
                enough to take the radio down until someone physically
                power-cycles the device.
                </span>
              )}
              closedLabel="More information about the driver risk"
              openLabel="Hide driver risk information"
              details={(
                <div>
                  <ul className="review-list">
                    {fatal.map((f) => (
                      <li key={`${f.device}-${f.defect_id}`}>
                        <strong>{f.device}</strong> — {f.summary}{' '}
                        <span className="review-muted">
                          [{f.confidence}]
                        </span>
                      </li>
                    ))}
                  </ul>
                  <div className="review-gap">
                    A radio that stops answering cannot be reached to confirm or
                    revert. Details and a mitigation are under each device below.
                  </div>
                </div>
              )}
              actions={<Toggle
                label="I understand this can take the radio down until someone power-cycles it"
                on={flow.ackFatal}
                onChange={flow.setAckFatal}
              />}
            />
          )}

          <Notice
            tone="accent"
            component="Apply behavior"
            alwaysOpen
            summary={applyWriteSummary(
              showOperation ? operationID : '',
              showOperation ? operation : null,
              showOperation && recoveringOperation,
            )}
            closedLabel="More information about Apply"
            openLabel="Hide Apply information"
            details={(
              <div>
                Apply is the only step that writes, and it stops at the first
                device that fails to limit a partial rollout. Devices that
                already applied stay changed; the result names exactly where it
                stopped. Every change is applied with a rollback armed — a
                device that comes back unhealthy reverts itself.
              </div>
            )}
          />
        </div>
        <div className="review-sheet-footer">
          {(reason || resultKind === 'attention') && (
            <p className="review-sheet-reason" id={reasonID}>{reason}</p>
          )}
          {flow.showContinue && (
            <>
              <Toggle
                label={`I agree to write ${flow.remaining.map((d) => d.name).join(', ')} only; ${flow.leftOut.length > 0 ? `leave ${flow.leftOut.map((d) => d.name).join(', ')} as they are` : 'no other devices will be written'}.`}
                on={flow.ackPartial}
                onChange={flow.setAckPartial}
              />
              {flow.remainingReason && <p className="review-sheet-reason" id={remainingReasonID}>{flow.remainingReason}</p>}
            </>
          )}
          <div className="review-sheet-actions">
            <Button onClick={() => void flow.runPreview()} disabled={busy !== '' || !canWrite}>
              {busy === 'preview' ? 'Checking every device…' : 'Preview changes'}
            </Button>
            {flow.showContinue && (
              <Button onClick={() => void flow.runRemaining()} disabled={flow.remainingDisabled}
                aria-describedby={flow.remainingDisabled && flow.remainingReason ? remainingReasonID : undefined}>
                Continue with {flow.remaining.length === 1 ? flow.remaining[0].name : `the other ${flow.remaining.length}`}
              </Button>
            )}
            <Button
              kind="primary"
              disabled={flow.applyDisabled}
              aria-describedby={flow.applyDisabled && reason ? reasonID : undefined}
              onClick={flow.runApply}
            >
              {flow.writeState.kind === 'applying' && flow.applyInFlight ? 'Applying…' : `Apply${flow.pending ? ` (${flow.pending})` : ''}`}
            </Button>
          </div>
        </div>
      </div>
    </>
  )
}

// ---------------------------------------------------------------------------
// The per-device diff an operator reads before applying anything

/** The preview, per device: unchanged devices in one line, every other device a section. */
function Preview({ p }: { p: PreviewResult }) {
  if (p.site_errors && p.site_errors.length > 0) {
    return (
      <div role="alert">
        <Banner tone="critical" expanded>
          No device was checked, because the configuration itself is not valid:
          <ul className="review-list">
            {p.site_errors.map((e) => (
              <li key={e}>{e}</li>
            ))}
          </ul>
        </Banner>
      </div>
    )
  }
  const total = p.devices.reduce((n, d) => n + d.changes.length, 0)
  // A paused device was not contacted and Apply leaves it out: it was not
  // checked, so it is neither "no changes" nor counted among those checked.
  const paused = p.devices.filter((d) => d.paused)
  const checked = p.devices.filter((d) => !d.paused)
  const quiet = (d: PreviewDevice) =>
    d.changes.length === 0 && !d.error && !d.blocked && !d.cautions?.length && !d.driver_defects?.length &&
    !d.drift?.length && !d.touches_traversal && !d.omitted?.length && !d.undetermined?.length &&
    !d.capability_cause && !d.deviations?.length
  const unchanged = checked.filter(quiet)
  return (
    <div className="review-preview">
      <div className="review-summary">
        {checked.length} device{checked.length === 1 ? '' : 's'} checked ·{' '}
        {total} change{total === 1 ? '' : 's'} pending
        {p.devices.length === 0
          ? ' — no adopted devices to compare or apply'
          : checked.length > 0 && total === 0 &&
            (paused.length > 0 ? ' — every device checked already matches the site model' : ' — every device already matches the site model')}
      </div>
      {checked.filter((d) => !quiet(d)).map((d) => (
        <section key={d.device_id} className="review-device" aria-label={`Apply preview · ${d.name}`}>
          <Notice
            tone={d.error || d.blocked || d.driver_defects?.some((f) => f.wlan && f.severity === 'radio-death')
              ? 'critical'
              : d.cautions?.length || d.touches_traversal || d.drift?.length
                ? 'warning'
                : 'accent'}
            component={`Apply preview · ${d.name}`}
            alwaysOpen
            summary={(
              <div>
                <div>
                  {d.name}{' '}
                  <span className="review-muted">
                    · {previewFunctionNames(d.functions, d.role)}
                  </span>
                </div>
                <div className="review-device-summary">
                  {previewBucketSummary(d)}
                </div>
              </div>
            )}
            closedLabel={`Show technical details for ${d.name}`}
            openLabel={`Hide technical details for ${d.name}`}
            details={<PreviewDeviceDetails d={d} />}
          />

          {d.error && <div role="alert"><Banner tone="critical" expanded>{d.error}</Banner></div>}

          {d.blocked && (
            <Banner tone="critical" expanded>
              Nothing will be applied to this device: something a person owns is
              in the way.
              <ul className="review-list">
                {d.conflicts?.map((c) => (
                  <li key={c}>{c}</li>
                ))}
              </ul>
            </Banner>
          )}

          {d.driver_defects?.filter((f) => f.wlan).map((f) => (
            <div role="alert" key={`${f.defect_id}.${f.wlan}`}>
              <Banner tone={f.severity === 'radio-death' ? 'critical' : 'warning'} expanded>
                {driverDefectConsequence(d.name, f)}
              </Banner>
            </div>
          ))}

          {/* Three lists, because they were one and the heading was true of
              about a fifth of it. A layer-2 loop warning and a section kept in
              place because we could not see the device were both being shown
              as "not an error — the hardware cannot take it", the first in
              muted grey and the second saying the reverse of what happened. */}
          {d.cautions && d.cautions.length > 0 && (
            <Banner tone="warning" expanded>
              These will be applied, and are worth a look first:
              <ul className="review-list">
                {d.cautions.map((o) => (
                  <li key={o}>{o}</li>
                ))}
              </ul>
            </Banner>
          )}

          {d.touches_traversal && (
            <div className="review-traversal">
              Edits this device's network or firewall configuration.
            </div>
          )}

          {d.drift && d.drift.length > 0 && (
            <Banner tone="warning" expanded>
              Someone edited config we own on this device. Applying will put it
              back to the site model.
              <ul className="review-list">
                {d.drift.map((x) => (
                  <li key={x}>{x}</li>
                ))}
              </ul>
            </Banner>
          )}
        </section>
      ))}
      {unchanged.length > 0 && checked.length > unchanged.length && (
        <p className="review-unchanged">
          No changes: {unchanged.map((d) => d.name).join(', ')}
        </p>
      )}
      {paused.length > 0 && (
        <p className="review-unchanged" data-paused="true">
          Not checked, polling paused: {paused.map((d) => d.name).join(', ')}. The controller did not contact{' '}
          {paused.length === 1 ? 'it' : 'them'} and Apply leaves {paused.length === 1 ? 'it' : 'them'} out; resume
          polling to include {paused.length === 1 ? 'it' : 'them'}.
        </p>
      )}
    </div>
  )
}

function driverDefectConsequence(device: string, defect: PreviewDriverDefect): string {
  const subject = `${defect.wlan}: ${defect.summary}`
  if (defect.severity === 'radio-death') {
    return `${subject} — Critical: This plan can take ${device}'s radio down until someone physically power-cycles the device. Rollback cannot cover a radio that stops answering.`
  }
  if (defect.severity === 'silently-ignored') {
    return `${subject} — Silently ignored: Apply will write this setting, but the driver is known not to honour it.`
  }
  return `${subject} — Degraded behavior: Apply will write this setting, but the driver is known to degrade the requested behavior.`
}

function previewBucketSummary(d: PreviewDevice): string {
  const buckets = [
    ...(d.error ? ['planning error'] : []),
    ...(d.blocked ? ['blocked'] : []),
    `${d.changes.length} planned change${d.changes.length === 1 ? '' : 's'}`,
    ...(d.cautions?.length
      ? [`${d.cautions.length} caution${d.cautions.length === 1 ? '' : 's'}`]
      : []),
    ...(d.driver_defects?.length
      ? [`${d.driver_defects.length} driver notice${d.driver_defects.length === 1 ? '' : 's'}`]
      : []),
    ...(d.omitted?.length
      ? [`${d.omitted.length} omission${d.omitted.length === 1 ? '' : 's'}`]
      : []),
    ...(d.undetermined?.length
      ? [`${d.undetermined.length} undetermined item${d.undetermined.length === 1 ? '' : 's'}`]
      : []),
    ...(d.capability_cause?.changes.length
      ? [`${d.capability_cause.changes.length} capability change${d.capability_cause.changes.length === 1 ? '' : 's'}`]
      : []),
    ...(d.deviations?.length
      ? [`${d.deviations.length} intentional deviation${d.deviations.length === 1 ? '' : 's'}`]
      : []),
    ...(d.drift?.length
      ? [`${d.drift.length} drift item${d.drift.length === 1 ? '' : 's'}`]
      : []),
    ...(d.touches_traversal ? ['management path affected'] : []),
  ]
  return buckets.join(' · ')
}

function PreviewDeviceDetails({ d }: { d: PreviewDevice }) {
  return (
    <div className="review-details">
      {d.changes.length === 0 ? (
        <div>No configuration changes were planned for this device.</div>
      ) : (
        <div>
          <strong>Exact configuration changes</strong>
          <ul className="review-list review-changes">
            {d.changes.map((c, i) => (
              <li key={`${i}-${c.config}.${c.section}`}>
                <span
                  data-action={c.action === 'remove' && !c.option ? 'remove' : c.action === 'create' ? 'create' : 'other'}
                  className="review-action"
                >
                  {c.action === 'remove' && c.option ? 'clear' : c.action}
                </span>{' '}
                <code>
                  {c.config}.{c.section}
                  {c.option ? `.${c.option}` : ''}
                </code>
                {c.options && c.options.length > 0 && (
                  <span className="review-muted">
                    {' '}— {c.options.length} option{c.options.length === 1 ? '' : 's'}
                    {c.touches_key && ', including the passphrase'}
                  </span>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}

      {d.driver_defects && d.driver_defects.length > 0 && (
        <div>
          <strong>Driver evidence</strong>
          {d.driver_defects.map((f) => (
            <div
              key={`${f.defect_id}.${f.wlan ?? ''}`}
              className="review-evidence"
            >
              <div className="review-evidence-title">
                {f.wlan ? `${f.wlan}: technical evidence` : `This hardware: ${f.summary}`}
                <span
                  className="review-muted"
                  title={
                    f.confidence === 'documented'
                      ? "From the device's own OpenWrt page, its driver documentation, or a maintainer"
                      : f.confidence === 'measured'
                        ? 'Reproduced on hardware by this project'
                        : f.confidence === 'reported'
                          ? 'A filed, accepted bug report'
                          : 'Repeated in forums with no primary source found — treat as a lead, not a fact'
                  }
                >
                  {' '}[{f.confidence}]
                </span>
              </div>
              <div className="review-muted">{f.detail}</div>
              {f.mitigation && (
                <div className="review-muted">
                  What to do instead: {f.mitigation}
                </div>
              )}
              {f.source && <div className="review-muted">Source: {f.source}</div>}
            </div>
          ))}
        </div>
      )}

      {d.omitted && d.omitted.length > 0 && (
        <div>
          <strong>Not rendered on this device</strong>
          <ul className="review-list">
            {d.omitted.map((item) => <li key={item}>{item}</li>)}
          </ul>
        </div>
      )}

      {d.undetermined && d.undetermined.length > 0 && (
        <div>
          <strong>Could not be determined, so nothing here was changed or removed</strong>
          <ul className="review-list">
            {d.undetermined.map((item) => <li key={item}>{item}</li>)}
          </ul>
        </div>
      )}

      {d.capability_cause && (
        <div>
          <strong>
            This device&apos;s capabilities changed <Age seconds={d.capability_cause.at} />,
            which may explain what is missing
          </strong>
          <ul className="review-list">
            {d.capability_cause.changes.map((item) => <li key={item}>{item}</li>)}
          </ul>
        </div>
      )}

      {d.deviations && d.deviations.length > 0 && (
        <div>
          <strong>This device intentionally deviates from the site model</strong>
          <ul className="review-list">
            {d.deviations.map((item) => <li key={item}>{item}</li>)}
          </ul>
        </div>
      )}
    </div>
  )
}

function previewFunctionNames(functions: DeviceFunction[] | undefined, role: string): string {
  const selected = functions !== undefined
    ? functions
    : role === 'gateway'
      ? ['gateway', 'ap', 'switch'] as DeviceFunction[]
      : role === 'ap'
        ? ['ap', 'switch'] as DeviceFunction[]
        : role === 'switch'
          ? ['switch'] as DeviceFunction[]
          : []
  if (selected.length === 0) return 'None — invalid record'
  const labels: Record<DeviceFunction, string> = {
    gateway: 'Gateway',
    ap: 'AP',
    switch: 'Switch',
  }
  return selected.map((item) => labels[item]).join(' · ')
}
