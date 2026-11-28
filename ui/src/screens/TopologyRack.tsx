import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { RefObject } from 'react'
import { api, ApiError } from '../lib/api'
import { useMedia } from '../lib/media'
import type { CablingMove, CablingProposals, PortVLANs, Rack, RackLayout, RackLayoutConflict, TopologyEdge, TopologyNode } from '../lib/api'
import { Button } from '../components/ui'
import { dateTimeMs, decimal } from '../lib/format'
import {
  RACK_HEIGHT_MAX, RACK_NAME_MAX, draftOf, isAdoptedDevice, partConcerns, rackOfDraft, rackPicture, rackProblems, rackSpan, slotKey,
  type DraftSlot, type RackDraft, type RackPicture, type RackProblem, type SlotPart,
} from './rackLayout'
import { Evidence, LineSample, confidenceWords, mediumWords, type Confidence } from './topologyEvidence'
import './TopologyRack.css'

/**
 * The physical rack drawing (Phase 39, owner decision D40): the site's one rack as an operator entered it, with the
 * current map's links between the devices in it. The controller cannot detect where a device sits, so every slot
 * says it was entered, by whom and when; the links are the map's, each with its own confidence and line style.
 * Nothing here reads from or writes to a router.
 */

const U_HEIGHT = 28
const U_HEIGHT_MAX = 64
/** The least distance between two link ends on one device: a 12 px port name above its own line, clear of the next. */
const END_GAP = 17
/** Room above a device's first link end for that end's port name, and below its last end. */
const LABEL_TOP = 14
const END_BOTTOM = 4
/** Average advance of the drawing's 12 px text, and of a port name. */
const CHAR_W = 6.8
const PORT_CHAR_W = 7
const GUTTER = 36
const LABEL_ZONE = 56
const LANE_GAP = 16
/** The cable check's window (internal/api/cabling.go MaxAge): a reading at or before the check's time less this is
 *  not current. */
const CABLE_MAX_AGE_MS = 31 * 60_000
/** Evidence source of the parent's own LLDP read (internal/topology SourceLLDP). */
const LLDP_SOURCE = 'lldp'
const RIGHT_PAD = 12
/** The least distance between a suggested move's run and a parallel line: its 6 px halo plus the widest line stroke. */
const HALO_CLEAR = 5
const DEFAULT_WIDTH = 640
const RACK_BODY_MAX = 560
/** Below this width the rack lists come first and the drawing, fitted to the screen, follows when asked for. */
const PHONE_WIDTH = 480
/** The cable check's toggle and section name (Phase 41; "Proposed cabling" in Phase 40). */
const CHECK_LABEL = 'Check cables'

const plural = (count: number, one: string, many = `${one}s`) => `${decimal(count)} ${count === 1 ? one : many}`

function rackConflict(body: unknown): RackLayout | null {
  const conflict = body as Partial<RackLayoutConflict> | undefined
  return conflict?.code === 'rack_changed' && conflict.layout && typeof conflict.layout.revision === 'number' ? conflict.layout : null
}

function cut(text: string, room: number, charWidth = CHAR_W) {
  const chars = Math.max(3, Math.floor(room / charWidth))
  return text.length > chars ? `${text.slice(0, chars - 1)}\u2026` : text
}

export function TopologyRack({ nodes, edges, disputed, nameOf, canEdit, editReason, openLinkID, reloadKey, snapshot, onShowLink, onShowNode, onLinkOrder }: {
  nodes: TopologyNode[]
  /** The current map's links: a pinned child has only its pin's link. */
  edges: TopologyEdge[]
  /** Pinned links the routers contradict, by edge id: drawn amber, as on the map. */
  disputed: ReadonlySet<string>
  nameOf: (id: string) => string
  canEdit: boolean
  editReason: string
  openLinkID: string | null
  /** Changes when the screen's Refresh is pressed: the rack is read again. */
  reloadKey: number
  /** The map response the screen accepted: a new one reads the rack again too. Compared by identity, so a new response
   *  with the same time is still a new map. */
  snapshot: object
  onShowLink: (id: string) => void
  onShowNode: (id: string) => void
  /** The rack's links in the order its lists show them, for the link panel's Previous and Next. */
  onLinkOrder: (ids: string[]) => void
}) {
  const [layout, setLayoutState] = useState<RackLayout | null>(null)
  // Revisions only grow (removing the rack keeps its row), so an answer older than the one shown is dropped: a slow
  // read that started before a save cannot draw the rack as it was. The ref holds the newest, for messages.
  const newest = useRef<RackLayout | null>(null)
  const setLayout = useCallback((next: RackLayout) => {
    if (!newest.current || newest.current.revision <= next.revision) newest.current = next
    setLayoutState(newest.current)
  }, [])
  const [readError, setReadError] = useState('')
  const [draft, setDraft] = useState<RackDraft | null>(null)
  const [base, setBase] = useState(0)
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState<{ tone: 'status' | 'alert'; text: string } | null>(null)
  const [confirmRemove, setConfirmRemove] = useState(false)
  // Problems are shown for what the operator has touched, or for everything once Save was pressed: an editor that has
  // just opened is not yet wrong.
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set())
  const [tried, setTried] = useState(false)
  const [focusSlot, setFocusSlot] = useState<number | 'add' | null>(null)
  const [width, setWidth] = useState(DEFAULT_WIDTH)
  const wrap = useRef<HTMLDivElement>(null)
  const section = useRef<HTMLElement>(null)
  const nameInput = useRef<HTMLInputElement>(null)
  const editButton = useRef<HTMLButtonElement>(null)
  const id = useId()
  // Proposed cabling (Phase 40, D40): off each time the rack is opened, for every account; the choice is not stored.
  // Off, nothing is asked for or shown. The view is kept with the rack revision it was worked out for and the time
  // its oldest reading stops being current, counted from when it was asked for (so time on the wire counts against it).
  const [proposalsOn, setProposalsOn] = useState(false)
  // Every rack read (the plain one, the one with the check, and the read-back after a lost write) gets a number and
  // aborts the one before; a toggle moves the number on too. Only the newest read may change anything, so a slow
  // answer never replaces a newer one or lands after the toggle is off.
  const rackRead = useRef<{ n: number; abort: AbortController | null }>({ n: 0, abort: null })
  const nextRead = useCallback(() => {
    rackRead.current.abort?.abort()
    const abort = new AbortController()
    const ticket = ++rackRead.current.n
    rackRead.current.abort = abort
    return { signal: abort.signal, current: () => ticket === rackRead.current.n }
  }, [])
  const cablingChecked = useRef(false)
  // The map response each check was asked under: a view is shown only beside the response it was asked with, so a
  // new map withholds it until the check asked with that map answers, whatever the new map changed.
  const mapAt = useRef(snapshot)
  // A layout effect runs before the effect that reads again on a new snapshot, so that read is asked under it.
  useLayoutEffect(() => { mapAt.current = snapshot }, [snapshot])
  const [cabling, setCabling] = useState<{ revision: number; view: CablingProposals; expiresAt: number | null; mapAt: object } | null>(null)
  const [cablingError, setCablingError] = useState('')
  const load = useCallback(async () => {
    const { signal, current } = nextRead()
    // The map and the check take the same controller lock: when they meet, the check waits a moment and asks again.
    const withRetry = async <T,>(read: () => Promise<T>): Promise<T> => {
      for (let attempt = 0; ; attempt++) {
        try {
          return await read()
        } catch (err) {
          const busy = err instanceof ApiError && err.status === 503 && (err.body as { code?: unknown } | undefined)?.code === 'topology_busy'
          if (!busy || attempt >= 4 || !current()) throw err
          await new Promise((resolve) => setTimeout(resolve, 1000))
          if (!current()) throw err
        }
      }
    }
    try {
      if (proposalsOn) {
        const asked = Date.now()
        const askedMap = mapAt.current
        const { proposals, ...rest } = await withRetry(() => api.rackWithProposals(signal))
        if (!current()) return
        setLayout(rest)
        cablingChecked.current = true
        // No cable checked means no reading to go stale: the map's own re-read is then the only refresh. A checked
        // view always has time left when worked out; one with none, or one that ran out on the way, is withheld at once.
        const life = proposals.valid_until - proposals.at
        setCabling({ revision: rest.revision, view: proposals, mapAt: askedMap,
          expiresAt: proposals.checked === 0 && life <= 0 ? null : asked + Math.max(0, life) })
        setCablingError('')
      } else {
        const next = await api.rack(signal)
        if (!current()) return
        setLayout(next)
      }
      setReadError('')
    } catch (err) {
      if (!current()) return
      const text = err instanceof Error ? err.message : 'the controller did not answer'
      // A failed check is the check's error, said in its own section; the rack shown is the last one read.
      if (proposalsOn) {
        setCabling(null)
        setCablingError(text)
      } else setReadError(text)
    }
  }, [setLayout, proposalsOn, nextRead])
  // Read again on Refresh and whenever the map is read again (its own cadence), so an open rack does not go stale and
  // the cables are checked again on the new readings; an open draft is kept. Turning proposals on reads the rack
  // with them.
  useEffect(() => { void load() }, [load, reloadKey, snapshot])
  useEffect(() => () => rackRead.current.abort?.abort(), [])
  const toggleProposals = () => {
    rackRead.current.n++
    rackRead.current.abort?.abort()
    cablingChecked.current = false
    setProposalsOn(!proposalsOn)
    setCabling(null)
    setCablingError('')
    setOpenFree(new Set())
    focusedMove.current = null
  }
  // Each move's "Why ... reads as free" disclosure state and the one holding focus, kept here rather than in the
  // section: crossing the phone width moves the section in the tree, and the remounted one opens and focuses the same.
  const [openFree, setOpenFree] = useState<ReadonlySet<string>>(() => new Set())
  const focusedMove = useRef<string | null>(null)
  // A save moves the rack to a new revision: a view worked out for the old one is not shown, so read it again.
  useEffect(() => {
    if (proposalsOn && !draft && layout && cabling && cabling.revision !== layout.revision) void load()
  }, [proposalsOn, draft, layout, cabling, load])
  // Past the moment its oldest reading stops being current, the view is withheld and read again.
  useEffect(() => {
    if (!cabling || cabling.expiresAt == null) return
    const timer = setTimeout(() => { setCabling(null); void load() }, Math.max(0, cabling.expiresAt - Date.now()))
    return () => clearTimeout(timer)
  }, [cabling, load])
  // Phones get the lists first and the drawing on request (it keeps 12 px text and scrolls sideways).
  const [drawingAsked, setDrawingAsked] = useState(false)

  useLayoutEffect(() => {
    const element = wrap.current
    if (!element || typeof ResizeObserver === 'undefined') return
    const measure = () => { if (element.clientWidth > 0) setWidth(element.clientWidth) }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [layout, draft])

  const devices = useMemo(() => nodes.filter(isAdoptedDevice).sort((a, b) => nameOf(a.id).localeCompare(nameOf(b.id))), [nodes, nameOf])
  const adopted = useMemo(() => new Set(devices.map((node) => node.id)), [devices])
  const storedSlots = useMemo(() => new Map((layout?.rack?.slots ?? []).map((slot) => [slot.node_id, slot])), [layout])
  const slotName = useCallback((slot: { node_id: string; label: string }) =>
    adopted.has(slot.node_id) ? nameOf(slot.node_id) : slot.node_id ? `${slot.label || slot.node_id} (no longer adopted)` : 'This slot', [adopted, nameOf])
  const problems = useMemo(() => draft
    ? rackProblems(draft, slotName, (node) => adopted.has(node), (node) => storedSlots.has(node))
    : [], [draft, slotName, adopted, storedSlots])
  const slotTouched = useCallback((index: number, part: SlotPart | undefined) => {
    const key = draft?.slots[index]?.key
    const parts = part === 'place' ? ['position', 'size'] : [part ?? 'device']
    return parts.some((name) => touched.has(`slot:${key}:${name}`))
  }, [draft, touched])
  const shownProblems = useMemo(() => tried ? problems : problems.filter((problem) =>
    problem.field ? touched.has(problem.field) : problem.slots.some((index) => slotTouched(index, problem.part))),
  [problems, touched, tried, slotTouched])
  const problemSlots = useMemo(() => new Set(shownProblems.flatMap((problem) => problem.slots)), [shownProblems])

  // While editing, the drawing shows the draft as far as it can be drawn: its height must be valid, and a slot whose
  // numbers are not yet whole is left out until they are.
  const shown: { rack: Rack; draft: boolean; outside: number; unplaced: string[] } | null = useMemo(() => {
    if (draft) {
      const height = Number(draft.height_u.trim())
      if (!/^\d+$/.test(draft.height_u.trim()) || height < 1 || height > RACK_HEIGHT_MAX) return null
      // A slot is drawn once its numbers are whole and it lies inside the rack; one past the top is listed as a
      // problem instead, since it has nowhere to be drawn. Its device is still in the rack: its links stay in the
      // rack's list, not under links leaving it.
      let outside = 0
      const unplaced: string[] = []
      const slots = draft.slots.flatMap((slot) => {
        const [position, size] = [slot.position_u.trim(), slot.height_u.trim()]
        if (!slot.node_id) return []
        if (!/^\d+$/.test(position) || !/^\d+$/.test(size) || Number(position) < 1 || Number(size) < 1) { unplaced.push(slot.node_id); return [] }
        if (Number(position) + Number(size) - 1 > height) { outside++; unplaced.push(slot.node_id); return [] }
        return [{ node_id: slot.node_id, label: slot.label, position_u: Number(position), height_u: Number(size) }]
      })
      return { rack: { name: draft.name, height_u: height, slots }, draft: true, outside, unplaced }
    }
    return layout?.rack ? { rack: layout.rack, draft: false, outside: 0, unplaced: [] } : null
  }, [draft, layout])
  const picture = useMemo(() => shown ? rackPicture(shown.rack, nodes, edges, shown.unplaced) : null, [shown, nodes, edges])
  const linkOrder = useMemo(() => picture ? [...picture.inside.map(({ edge }) => edge), ...picture.unplaced, ...picture.leaving.map(({ edge }) => edge)]
    .map((edge) => String(edge.id)) : [], [picture])
  useEffect(() => { onLinkOrder(linkOrder) }, [linkOrder, onLinkOrder])

  const unchanged = useMemo(() => {
    if (!draft || problems.length > 0) return true
    const next = rackOfDraft(draft)
    const now = layout?.rack
    return !!now && now.name === next.name && now.height_u === next.height_u && now.slots.length === next.slots.length &&
      next.slots.every((slot) => {
        const was = now.slots.find((stored) => stored.node_id === slot.node_id)
        return was && was.position_u === slot.position_u && was.height_u === slot.height_u
      })
  }, [draft, problems, layout])

  const startEditing = () => {
    if (!layout) return
    setDraft(draftOf(layout.rack))
    setBase(layout.revision)
    setMessage(null)
    setConfirmRemove(false)
    setTouched(new Set())
    setTried(false)
    requestAnimationFrame(() => nameInput.current?.focus())
  }
  const stopEditing = (text?: string) => {
    setDraft(null)
    setMessage(text ? { tone: 'status', text } : null)
    requestAnimationFrame(() => editButton.current?.focus())
  }
  const failed = (err: unknown, what: string) => {
    const conflict = err instanceof ApiError && err.status === 409 ? rackConflict(err.body) : null
    if (conflict) {
      setLayout(conflict)
      // A Refresh may already have read a newer rack than the one in this answer: name and retry from the newest.
      const theirs = newest.current ?? conflict
      setBase(theirs.revision)
      setMessage({ tone: 'alert', text: theirs.rack
        ? `${theirs.updated_by || 'Someone'} changed the rack after you opened it; nothing was ${what}. Their rack is the saved one now. The form and the drawing still show your entries: Cancel to see their rack, or save again to replace it for everyone.`
        : `${theirs.updated_by || 'Someone'} removed the rack after you opened it; nothing was ${what}. The form still shows your entries: Cancel to leave it removed, or save again to enter your rack for everyone.` })
      return
    }
    setMessage({ tone: 'alert', text: `The rack was not ${what}: ${err instanceof Error ? err.message : 'the controller did not answer'}. Nothing changed.` })
  }
  // No answer (the connection dropped, or a proxy gave up): the write may or may not have happened, so the rack is
  // read again before the operator is told either. The newest rack known decides, so a Refresh that already read a
  // later revision is not overruled by this older read. `landed` says whether a rack is the one this write leaves.
  const unanswered = async (what: string, landed: (now: RackLayout) => boolean, done: string) => {
    let read = true
    // The read-back takes a read number like any other, so an older Refresh cannot land after it.
    const { signal, current } = nextRead()
    try {
      const next = await api.rack(signal)
      if (current()) { setLayout(next); setReadError('') } else read = false
    } catch { read = false }
    const now = newest.current
    if (!now || now.revision === base) {
      setMessage({ tone: 'alert', text: read
        ? `The controller did not answer, and reading the rack again shows it was not ${what}: it is unchanged. The form still shows your entries.`
        : `The controller did not answer, so it is not known whether the rack was ${what}. The form still shows your entries; press Refresh before trying again.` })
      return
    }
    if (landed(now)) {
      stopEditing(done)
      return
    }
    setBase(now.revision)
    setMessage({ tone: 'alert', text: `The controller did not answer, and the saved rack is now one by ${now.updated_by || 'someone'} that is not yours. The form still shows your entries: Cancel to see the saved rack, or ${what === 'saved' ? 'save' : 'remove it'} again.` })
  }
  // A gateway or proxy timeout says nothing about whether the controller committed the write.
  const lost = (err: unknown) => !(err instanceof ApiError) || err.status === 502 || err.status === 503 || err.status === 504
  // While a write is pending the form is locked, so nothing typed meanwhile is lost; focus returns to where it was.
  const locked = async (write: () => Promise<void>) => {
    const was = document.activeElement instanceof HTMLElement ? document.activeElement : null
    setSaving(true)
    try {
      await write()
    } finally {
      setSaving(false)
      requestAnimationFrame(() => { if (was?.isConnected && document.activeElement === document.body) was.focus() })
    }
  }
  const save = async () => {
    if (!draft || saving) return
    if (problems.length > 0) {
      setTried(true)
      requestAnimationFrame(() => section.current?.querySelector<HTMLElement>('.rack-editor [aria-invalid="true"]')?.focus())
      return
    }
    const rack = rackOfDraft(draft)
    const sent = rack.slots.map(({ node_id, position_u, height_u }) => ({ node_id, position_u, height_u }))
    setMessage(null)
    await locked(async () => {
      try {
        const result = await api.saveRack(base, rack.name, rack.height_u, sent)
        setLayout(result.layout)
        stopEditing(result.changed ? 'Rack saved. Everyone on this site now sees this rack.' : 'Nothing had changed; the rack is as it was.')
      } catch (err) {
        if (lost(err)) {
          await unanswered('saved', (now) => !!now.rack && now.rack.name === rack.name && now.rack.height_u === rack.height_u &&
            now.rack.slots.length === sent.length && sent.every((slot) => now.rack!.slots.some((stored) =>
              stored.node_id === slot.node_id && stored.position_u === slot.position_u && stored.height_u === slot.height_u)),
          'The controller did not answer, but reading the rack again shows it saved. Everyone on this site now sees this rack.')
        } else failed(err, 'saved')
      }
    })
  }
  const remove = async () => {
    if (!layout || saving) return
    await locked(async () => {
      try {
        const result = await api.removeRack(base)
        setLayout(result.layout)
        setConfirmRemove(false)
        stopEditing('Rack removed for everyone on this site. No device or router was changed.')
      } catch (err) {
        setConfirmRemove(false)
        if (lost(err)) {
          await unanswered('removed', (now) => !now.rack,
            'The controller did not answer, but reading the rack again shows it removed for everyone on this site. No device or router was changed.')
        } else failed(err, 'removed')
      }
    })
  }

  const update = (change: Partial<RackDraft>) => {
    setTouched((now) => new Set([...now, ...Object.keys(change).map((key) => key === 'height_u' ? 'height' : key)]))
    setDraft((value) => value ? { ...value, ...change } : value)
  }
  const updateSlot = (index: number, change: Partial<DraftSlot>) => {
    const key = draft?.slots[index]?.key
    const fields = Object.keys(change).flatMap((name) => name === 'node_id' ? ['device'] : name === 'position_u' ? ['position'] : name === 'height_u' ? ['size'] : [])
    if (key != null) setTouched((now) => new Set([...now, ...fields.map((name) => `slot:${key}:${name}`)]))
    setDraft((value) => value ? { ...value, slots: value.slots.map((slot, at) => at === index ? { ...slot, ...change } : slot) } : value)
  }
  const unused = draft ? devices.filter((node) => !draft.slots.some((slot) => slot.node_id === node.id)) : []
  // A new row names the first unplaced device and leaves its place blank: the bottom U and height are what the
  // operator types, never a guess of ours.
  const addSlot = () => {
    if (!draft || unused.length === 0) return
    const key = slotKey()
    setDraft({ ...draft, slots: [...draft.slots, { key, node_id: unused[0].id, label: '', position_u: '', height_u: '' }] })
    setFocusSlot(key)
  }
  const removeSlot = (index: number) => {
    if (!draft) return
    const next = draft.slots[index + 1] ?? draft.slots[index - 1]
    setDraft({ ...draft, slots: draft.slots.filter((_, at) => at !== index) })
    setFocusSlot(next ? next.key : 'add')
  }

  if (!layout) {
    return (
      <section className="rack" aria-label="Rack">
        {readError
          ? <div className="topology-state" role="alert">The rack could not be read ({readError}).
            <button type="button" className="topology-text-button" onClick={() => void load()}>Retry</button></div>
          : <div className="topology-state"><span role="status">Loading the rack…</span></div>}
      </section>
    )
  }

  const entered = layout.rack && layout.updated_by
    ? `Last saved by ${layout.updated_by}, ${dateTimeMs(layout.updated_at)}.`
    : ''
  // The view is shown only for the stored rack it was worked out for, never over a draft, and only its rows whose
  // link the map still draws as the same measured cable: same ends, same port. Others are withheld until re-read.
  const proposalView = proposalsOn && !draft && layout.rack && picture && cabling && cabling.revision === layout.revision &&
    cabling.mapAt === snapshot && (cabling.expiresAt == null || cabling.expiresAt > Date.now())
    ? currentCabling(cabling.view, edges, picture.inside.map(({ edge }) => edge)) : null
  const drawnMoves = proposalView && picture ? proposalView.view.moves : []
  const phone = width < PHONE_WIDTH
  const proposalStatus = !proposalsOn || cablingError ? ''
    : !proposalView ? (cablingChecked.current ? 'Rechecking against the latest readings…' : 'Checking the measured cables…')
      : proposalView.changed > 0 ? 'Rechecking: the map has changed since the last check.'
        : proposalView.view.moves.length + proposalView.view.left_out.length > 0
          ? `${plural(proposalView.view.moves.length + proposalView.view.left_out.length, 'measured cable')} with a port fault: ${proposalView.view.moves.length === 0
            ? 'no move is suggested' : plural(proposalView.view.moves.length, 'suggested move')}. Listed below.`
          : cablingEmpty(proposalView.view)
  return (
    <section ref={section} className="rack" aria-labelledby={`${id}-title`}>
      <header className="rack-head">
        <div className="rack-title">
          <h2 id={`${id}-title`}>{layout.rack ? <>Rack: {layout.rack.name}<span className="rack-size"> · {layout.rack.height_u} U</span></> : 'Rack'}</h2>
          {layout.rack && (
            <p className="rack-provenance">
              <span className="rack-entered-mark" aria-hidden="true" />
              Every position and height here was typed in. {entered} The controller cannot detect where a device sits.
            </p>
          )}
        </div>
        {!draft && (
          <div className="rack-actions">
            {layout.rack && (
              <button type="button" className="topology-tool rack-proposal-toggle" aria-pressed={proposalsOn} onClick={toggleProposals}
                aria-describedby={`${id}-proposal-hint`}>
                <span className="rack-proposal-toggle-box" aria-hidden="true">
                  {proposalsOn && (
                    <svg viewBox="0 0 12 12" width="12" height="12" focusable="false"><polyline points="2.5,6.5 5,9 9.5,3.5" /></svg>
                  )}
                </span>{CHECK_LABEL}
              </button>
            )}
            <button ref={editButton} type="button" className="topology-tool" disabled={!canEdit} onClick={startEditing}
              aria-describedby={canEdit ? undefined : `${id}-access`}>{layout.rack ? 'Edit rack' : 'Enter a rack'}</button>
            {layout.rack && (
              <span id={`${id}-proposal-hint`} className="topology-note rack-proposal-hint">
                {proposalsOn
                  ? <>
                    <span className="rack-proposal-caveat">
                      Advice, not observations. A move is suggested only to a port that reads as free in the same bridge,
                      one that filters no VLAN (configured, not observed), and an empty-looking socket can hold a cable to
                      a switched-off device: look first.
                    </span>
                    <span role="status" aria-live="polite">{proposalStatus}</span>
                  </>
                  : 'Off: nothing is worked out or shown. When on, it checks the measured cables in this rack and may suggest a port move. It is off again each time the rack is opened.'}
              </span>
            )}
            {!canEdit && <span id={`${id}-access`} className="topology-note">{editReason}</span>}
          </div>
        )}
      </header>
      {readError && <div role="status" className="topology-note">The rack could not be read again ({readError}); this is the rack as last read.</div>}
      {message && <div role={message.tone} className={message.tone === 'alert' ? 'rack-message rack-message-alert' : 'rack-message'}>{message.text}</div>}

      {!layout.rack && !draft && (
        <div className="rack-empty">
          <p><strong>No rack has been entered for this site.</strong></p>
          <p>
            The rack drawing shows where devices sit and the map&apos;s links between them. The controller cannot detect
            positions: an operator types in the rack&apos;s height and each device&apos;s slot, and everyone on this site sees the
            same drawing.
          </p>
        </div>
      )}

      {draft && (
        <RackEditor
          id={id}
          draft={draft}
          devices={devices}
          slotName={slotName}
          adopted={adopted}
          problems={shownProblems}
          hidden={problems.length - shownProblems.length}
          problemSlots={problemSlots}
          nameInput={nameInput}
          saving={saving}
          canSave={!unchanged || problems.length > 0}
          unchanged={unchanged && problems.length === 0}
          canRemove={!!layout.rack}
          confirmRemove={confirmRemove}
          focusSlot={focusSlot}
          onFocused={() => setFocusSlot(null)}
          onUpdate={update}
          onUpdateSlot={updateSlot}
          onAdd={addSlot}
          addable={unused.length > 0}
          onRemoveSlot={removeSlot}
          onSave={() => void save()}
          onCancel={() => stopEditing()}
          onAskRemove={() => setConfirmRemove(true)}
          onKeep={() => setConfirmRemove(false)}
          onRemove={() => void remove()}
        />
      )}

      {shown && picture && (
        <div ref={wrap} className="rack-drawing-wrap">
          {shown.draft && (
            <p className="rack-draft-note" role="note">
              Unsaved: the drawing shows the form as typed. Slots with a problem are outlined in amber.
              {shown.outside > 0 && ` ${shown.outside === 1 ? 'One slot goes' : `${decimal(shown.outside)} slots go`} past the top of the rack and is not drawn.`}
            </p>
          )}
          {phone && !shown.draft && (
            <>
              {proposalsOn && <CablingSection view={proposalView?.view ?? null} changed={proposalView?.changed ?? 0} error={cablingError} nameOf={nameOf}
                openFree={openFree} setOpenFree={setOpenFree} focusedMove={focusedMove} />}
              <RackLists picture={picture} nameOf={nameOf} openLinkID={openLinkID} onShowLink={onShowLink} onShowNode={onShowNode} draft={shown.draft} />
              <div>
                <button type="button" className="topology-tool" aria-expanded={drawingAsked} onClick={() => setDrawingAsked(!drawingAsked)}>
                  {drawingAsked ? 'Hide the drawing' : 'Show the drawing'}
                </button>
              </div>
            </>
          )}
          {(!phone || shown.draft || drawingAsked) && (
            <RackDrawing rack={shown.rack} picture={picture} width={width} nameOf={nameOf}
              problems={shown.draft ? problemSlotNodes(draft!, problemSlots) : new Set()}
              disputed={disputed} openLinkID={openLinkID} onShowLink={onShowLink} onShowNode={onShowNode} scrolls={phone}
              moves={shown.draft ? [] : drawnMoves} checkOn={proposalsOn && !shown.draft} />
          )}
          {(!phone || shown.draft) && (
            <>
              {proposalsOn && !shown.draft && (
                <CablingSection view={proposalView?.view ?? null} changed={proposalView?.changed ?? 0} error={cablingError} nameOf={nameOf}
                  openFree={openFree} setOpenFree={setOpenFree} focusedMove={focusedMove} />
              )}
              <RackLists picture={picture} nameOf={nameOf} openLinkID={openLinkID} onShowLink={onShowLink} onShowNode={onShowNode} draft={shown.draft} />
            </>
          )}
        </div>
      )}
      {draft && !shown && <p className="topology-note">The drawing appears once the rack height is a whole number from 1 to {RACK_HEIGHT_MAX}.</p>}
    </section>
  )
}

function problemSlotNodes(draft: RackDraft, indexes: ReadonlySet<number>) {
  return new Set([...indexes].map((index) => draft.slots[index]?.node_id).filter(Boolean))
}
/** Room kept for suggested moves beside the observed links: move lanes, the longest move label in characters, and
 *  move ends by device. */
interface Reserve { lanes: number; chars: number; ends: ReadonlyMap<string, number> }
const NO_RESERVE: Reserve = { lanes: 0, chars: 0, ends: new Map() }

function RackDrawing({ rack, picture, width, nameOf, problems, disputed, openLinkID, onShowLink, onShowNode, scrolls, moves, checkOn }: {
  rack: Rack
  picture: RackPicture
  width: number
  nameOf: (id: string) => string
  problems: ReadonlySet<string>
  disputed: ReadonlySet<string>
  openLinkID: string | null
  onShowLink: (id: string) => void
  onShowNode: (id: string) => void
  /** On a phone the drawing is fitted to the screen and, only when it still does not fit, scrolls sideways in its own
   *  frame; the note and legend wrap at the screen's width. */
  scrolls: boolean
  /** Suggested moves to draw (empty when the check is off): each in its own lane beyond the observed links, never in
   *  an observed link's style. */
  moves: CablingMove[]
  /** Whether the cable check is on: while it is, the room moves were drawn in is kept (see below). */
  checkOn: boolean
}) {
  // On a phone or any touch screen the drawing opens nothing: the 44 px rows of the lists are the way in.
  const coarse = useMedia('(pointer: coarse)')
  const listActs = scrolls || coarse
  // In a draft, a link that touches a slot with a problem is listed only: its slot may be drawn squeezed beside
  // another, and a line from it could run through its neighbour.
  const drawn = picture.inside.filter(({ edge }) => !problems.has(edge.child_id) && !problems.has(edge.parent_id))
  const heldBack = picture.inside.length - drawn.length + picture.unplaced.length
  const observedLanes = drawn.reduce((most, link) => Math.max(most, link.lane + 1), 0)
  const slotOf = new Map(picture.slots.map(({ slot }) => [slot.node_id, slot]))
  const middle = (id: string) => {
    const slot = slotOf.get(id)!
    return slot.position_u + slot.height_u / 2
  }
  const columnOf = slotColumns(picture.slots.map(({ slot }) => slot))
  const portText = (port: string | undefined, room: number) => port ? cut(port, room, PORT_CHAR_W) : '?'
  // A slot's name as drawn in a box w wide, cut to leave room for its span tag.
  const slotText = ({ slot, node }: RackPicture['slots'][number], w: number) => {
    const room = w - 8
    const span = rackSpan(slot.position_u, slot.height_u)
    const tag = room > 220 ? `${span} · entered` : span
    const name = node ? nameOf(slot.node_id) : `${slot.label || slot.node_id} · no longer adopted`
    const state = node && node.online === false ? ' · offline' : ''
    return { name, state, span, tag, text: cut(name + state, room - tag.length * CHAR_W - 12) }
  }
  const moveText = (move: CablingMove) => `suggested: ${move.to_port}`
  // Each move's lane outside every observed lane, packed among the moves the same way observed links are.
  const pack = (candidates: CablingMove[]) => {
    const moveLanes: Array<Array<readonly [number, number]>> = []
    const placed = candidates.map((move) => {
      const [a, b] = [middle(move.child_id), middle(move.parent_id)]
      const [low, high] = [Math.min(a, b), Math.max(a, b)]
      let lane = moveLanes.findIndex((used) => used.every(([l, h]) => high < l || low > h))
      if (lane < 0) { lane = moveLanes.length; moveLanes.push([]) }
      moveLanes[lane].push([low, high])
      return { move, lane: observedLanes + lane }
    })
    // The ends each device needs for these moves.
    const ends = new Map<string, number>()
    for (const { move } of placed) for (const id of [move.child_id, move.parent_id]) ends.set(id, (ends.get(id) ?? 0) + 1)
    return { placed, lanes: moveLanes.length, chars: placed.reduce((most, { move }) => Math.max(most, moveText(move).length), 0), ends }
  }
  // The drawing for a set of placed moves within the room reserved for moves (lanes beyond the observed ones, the
  // longest label, and end positions on each device after its observed ends). The observed links are laid out from
  // themselves and that room alone, never from the moves drawn, so their boxes, ends, lanes and labels are the same
  // while the moves are withheld and when they return.
  const plan = (placedMoves: ReturnType<typeof pack>['placed'], room: Reserve) => {
    const lanes = observedLanes + room.lanes
    // From the first lane to the last: no gap is left after the last cable.
    const spread = lanes > 0 ? (lanes - 1) * LANE_GAP : 0
    // Room beside the rack for the longest parent port, or reserved move label, in full, as far as the width allows
    // with a readable rack body.
    const longest = Math.max(room.chars, drawn.reduce((most, { edge }) => Math.max(most, (edge.parent_port || '?').length), 0))
    const labelZone = Math.max(LABEL_ZONE, Math.min(Math.ceil(longest * PORT_CHAR_W) + 12, width - GUTTER - 140 - spread - RIGHT_PAD))
    const channel = lanes > 0 ? labelZone + spread + RIGHT_PAD : RIGHT_PAD
    // As wide as a rack reads on screen: wider rows put the cable channel far from the names it joins.
    const body = Math.max(140, Math.min(RACK_BODY_MAX, width - GUTTER - channel))
    const bodyRight = GUTTER + body

    // The observed link ends on each device, highest other end first, so links to higher devices leave nearer its top.
    const byDevice = new Map<string, Array<{ key: string; other: number }>>()
    const addEnds = (into: typeof byDevice, key: string, child: string, parent: string) => {
      for (const [end, other] of [[child, parent], [parent, child]] as const) {
        const list = into.get(end) ?? []
        list.push({ key: `${key}:${end}`, other: middle(other) })
        into.set(end, list)
      }
    }
    for (const { edge } of drawn) addEnds(byDevice, String(edge.id), edge.child_id, edge.parent_id)
    // A U is drawn taller when a device's ends (its observed ends and those reserved for moves) would otherwise sit
    // closer than END_GAP, with LABEL_TOP above the first end for its port name, up to U_HEIGHT_MAX. A device whose ends
    // still do not fit has its port names in the lists below only, rather than names that could be read against the
    // wrong line.
    const block = (count: number) => LABEL_TOP + (count - 1) * END_GAP + END_BOTTOM
    const count = (device: string) => (byDevice.get(device)?.length ?? 0) + (room.ends.get(device) ?? 0)
    const unit = Math.min(U_HEIGHT_MAX, Math.max(U_HEIGHT, ...picture.slots.filter(({ slot }) => count(slot.node_id) > 0).map(({ slot }) =>
      Math.ceil((block(count(slot.node_id)) + 6) / slot.height_u))))
    const top = (position: number, size: number) => (rack.height_u - (position + size - 1)) * unit

    // Overlapping slots (only a draft can have them) share the width side by side, so both stay readable; a link
    // leaves from its own slot's right edge.
    const box = (id: string) => {
      const [column, columns] = columnOf.get(id) ?? [0, 1]
      // Many overlapping draft slots share one row: each keeps a sliver rather than a zero or negative width.
      const w = Math.max(4, (body - 8 - (columns - 1) * 4) / columns)
      return { x: GUTTER + 4 + column * (w + 4), w }
    }
    const ends = new Map<string, number>()
    const unlabelled = new Set<string>()
    // The reserved positions on each device after its observed ends, for the moves' ends.
    const free = new Map<string, number[]>()
    for (const { slot } of picture.slots) {
      const all = count(slot.node_id)
      if (all === 0) continue
      const y0 = top(slot.position_u, slot.height_u) + 3
      const space = slot.height_u * unit - 6
      const list = byDevice.get(slot.node_id) ?? []
      list.sort((a, b) => b.other - a.other)
      if (space < block(all)) {
        unlabelled.add(slot.node_id)
        list.forEach((end, index) => ends.set(end.key, y0 + (space * (index + 1)) / (all + 1)))
        continue
      }
      // The ends as one block, centred in the slot: the first has its port name's height above it.
      const start = y0 + (space - block(all)) / 2 + LABEL_TOP
      list.forEach((end, index) => ends.set(end.key, start + index * END_GAP))
      free.set(slot.node_id, Array.from({ length: all - list.length }, (_, index) => start + (list.length + index) * END_GAP))
    }
    // The moves' ends in the reserved positions, highest other end first.
    const moveEnds = new Map<string, Array<{ key: string; other: number }>>()
    for (const { move } of placedMoves) addEnds(moveEnds, move.id, move.child_id, move.parent_id)
    for (const [device, list] of moveEnds) {
      list.sort((a, b) => b.other - a.other)
      const places = free.get(device) ?? []
      list.forEach((end, index) => { if (index < places.length) ends.set(end.key, places[index]) })
    }
    const laneX = (lane: number) => bodyRight + labelZone + lane * LANE_GAP
    const rightOf = (id: string) => { const b = box(id); return b.x + b.w }
    const portRoom = (parent: string, lane: number) => laneX(lane) - rightOf(parent) - 8
    // The text each observed port name is drawn with.
    const portTexts = drawn.map(({ edge, lane }) => unlabelled.has(edge.parent_id) ? null : portText(edge.parent_port, portRoom(edge.parent_id, lane)))
    const shortened = drawn.filter(({ edge }, index) => edge.parent_port && portTexts[index] !== null && portTexts[index] !== edge.parent_port).length
    // A move is drawn only with both ends attached and its "suggested: port" label in full, never as an unlabelled
    // dashed line that could be read as an observed one.
    const labelled = placedMoves.filter(({ move, lane }) =>
      ends.has(`${move.id}:${move.child_id}`) && ends.has(`${move.id}:${move.parent_id}`) &&
      portText(moveText(move), portRoom(move.parent_id, lane)) === moveText(move))
    // The three straight runs of a line: out of the child, along its lane, into the parent.
    const runs = (key: string, child: string, parent: string, lane: number) => {
      const [yc, yp, x] = [ends.get(`${key}:${child}`)!, ends.get(`${key}:${parent}`)!, laneX(lane)]
      return [{ across: true, at: yc, from: rightOf(child), to: x }, { across: false, at: x, from: yc, to: yp }, { across: true, at: yp, from: rightOf(parent), to: x }]
    }
    type Run = ReturnType<typeof runs>[number]
    // A move's halo opens a gap where it crosses a line, but must never run alongside one closer than HALO_CLEAR,
    // where it would erase a stretch of that line (two ends squeezed together on a device too small to label them).
    const alongside = (a: Run, b: Run) => a.across === b.across && Math.abs(a.at - b.at) < HALO_CLEAR &&
      Math.min(Math.max(a.from, a.to), Math.max(b.from, b.to)) - Math.max(Math.min(a.from, a.to), Math.min(b.from, b.to)) > 0
    const others = drawn.flatMap(({ edge, lane }) => runs(String(edge.id), edge.child_id, edge.parent_id, lane))
    const moveRuns = labelled.map(({ move, lane }) => runs(move.id, move.child_id, move.parent_id, lane))
    const clear = moveRuns.every((mine, index) => mine.every((run) =>
      [...others, ...moveRuns.filter((_, other) => other !== index).flat()].every((line) => !alongside(run, line))))
    return { labelled, clear, portTexts, labelZone, body, bodyRight, total: GUTTER + body + channel, unit, height: rack.height_u * unit, top, box, ends, unlabelled, shortened }
  }
  // While the check stays on, the drawing keeps the room the moves it has drawn needed, so a recheck that withholds
  // them for a moment, and their return, leave every observed box, end, lane and label where it was; the drawing may
  // change once, when moves are first drawn. Turning the check off gives the room back. Moves are drawn only when every
  // move whose measured link is drawn fits with its label in full and both ends attached, clear of every observed line,
  // at no cost to any observed port name (none cut shorter, none moved to the lists) and without widening the drawing
  // past the frame (where it would be scaled down, every observed label with it); otherwise none is drawn, all are
  // listed with the cable check, and no room is taken for them. On a phone moves are listed only: the drawing may
  // scroll, and a label off screen would leave a line that reads as an observed one.
  const reserved = useRef<Reserve>(NO_RESERVE)
  if (!checkOn) reserved.current = NO_RESERVE
  const candidates = (scrolls ? [] : moves).filter((move) => drawn.some(({ edge }) => String(edge.id) === String(move.edge_id)))
  const bare = plan([], NO_RESERVE)
  const observed = reserved.current === NO_RESERVE ? bare : plan([], reserved.current)
  const packed = pack(candidates)
  const endRoom = new Map(reserved.current.ends)
  for (const [device, n] of packed.ends) endRoom.set(device, Math.max(endRoom.get(device) ?? 0, n))
  const room: Reserve = { lanes: Math.max(reserved.current.lanes, packed.lanes), chars: Math.max(reserved.current.chars, packed.chars), ends: endRoom }
  const withMoves = candidates.length > 0 ? plan(packed.placed, room) : observed
  const fits = withMoves.labelled.length === candidates.length && withMoves.clear && withMoves.total <= Math.max(width, bare.total) &&
    withMoves.portTexts.every((text, index) => text === bare.portTexts[index])
  if (fits && checkOn && candidates.length > 0) reserved.current = room
  const { labelled: labelledMoves, labelZone, body, bodyRight, total, unit, height, top, box, ends, unlabelled, shortened } = fits ? withMoves : observed
  const listOnly = moves.length - labelledMoves.length
  const counts: Partial<Record<Confidence, number>> = {}
  drawn.forEach(({ edge }) => { counts[edge.confidence] = (counts[edge.confidence] ?? 0) + 1 })
  // On a phone the lists come before the drawing, so nothing here says "below".
  const lists = scrolls ? 'the link list' : 'the list below'
  const summary = `${rack.name}, ${rack.height_u} U, as entered: ${picture.slots.map(({ slot, node }) =>
    `${node ? nameOf(slot.node_id) : `${slot.label} (no longer adopted)`} at ${rackSpan(slot.position_u, slot.height_u)}`).join('; ') || 'no devices'}. ` +
    `${plural(picture.inside.length, 'link')} between devices in the rack, listed ${scrolls ? 'in the link list' : 'below'}.` +
    (labelledMoves.length > 0 ? ` ${plural(labelledMoves.length, 'suggested move')}, advice and not observed, drawn as separate long-dashed lines and listed with the cable check: ${
      labelledMoves.map(({ move }) => `${nameOf(move.parent_id)} ${move.from_port} to ${move.to_port}`).join('; ')}.` : '')
  const svg = (
      <svg className="rack-svg" width={total} height={height + 2} viewBox={`0 -1 ${total} ${height + 2}`} role="img" aria-label={summary}>
        <defs>
          <pattern id="rack-hatch" width="8" height="8" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
            <line x1="0" y1="0" x2="0" y2="8" className="rack-hatch-line" />
          </pattern>
        </defs>
        <rect className="rack-frame" x={GUTTER} y={0} width={body} height={height} />
        {Array.from({ length: rack.height_u }, (_, index) => {
          const u = rack.height_u - index
          return (
            <g key={u}>
              {index > 0 && <line className="rack-u-line" x1={GUTTER} x2={bodyRight} y1={index * unit} y2={index * unit} />}
              <text className="rack-u-number" x={GUTTER - 6} y={index * unit + unit / 2} textAnchor="end" dominantBaseline="central">{u}</text>
            </g>
          )
        })}
        {picture.slots.map((item) => {
          const { slot, node } = item
          const y = top(slot.position_u, slot.height_u)
          const h = slot.height_u * unit
          const { x, w } = box(slot.node_id)
          const { name, state, span, tag, text } = slotText(item, w)
          return (
            <g key={slot.node_id} className="rack-slot" data-removed={node ? undefined : 'true'} data-problem={problems.has(slot.node_id) || undefined}
              onClick={node && !listActs ? () => onShowNode(slot.node_id) : undefined}>
              <title>{`${name}${state}, ${span}: position and height entered by an operator`}</title>
              <rect className="rack-slot-box" x={x} y={y + 2} width={w} height={h - 4} rx={3} />
              {!node && <rect className="rack-slot-hatch" x={x} y={y + 2} width={w} height={h - 4} rx={3} fill="url(#rack-hatch)" />}
              <text className="rack-slot-name" x={x + 8} y={y + h / 2} dominantBaseline="central">{text}</text>
              <text className="rack-slot-span" x={x + w - 8} y={y + h / 2} textAnchor="end" dominantBaseline="central">{tag}</text>
            </g>
          )
        })}
        {drawn.map(({ edge, lane }) => {
          const x = bodyRight + labelZone + lane * LANE_GAP
          const yc = ends.get(`${edge.id}:${edge.child_id}`)!
          const yp = ends.get(`${edge.id}:${edge.parent_id}`)!
          const [xc, xp] = [edge.child_id, edge.parent_id].map((id) => { const b = box(id); return b.x + b.w })
          const d = `M ${xc} ${yc} H ${x} V ${yp} H ${xp}`
          const label = `${nameOf(edge.child_id)} to ${nameOf(edge.parent_id)}${edge.parent_port ? ` ${edge.parent_port}` : ''}, ${confidenceWords[edge.confidence]}`
          return (
            <g key={edge.id} className="topology-link rack-link" data-confidence={edge.confidence} data-edges={String(edge.id)}
              data-disputed={disputed.has(String(edge.id)) || undefined} data-highlighted={openLinkID === String(edge.id) || undefined}
              onClick={listActs ? undefined : () => onShowLink(String(edge.id))}>
              <title>{label}</title>
              {/* On a phone or a touch screen the 44 px rows of the link list open a link; a 12 px stroke is no touch target. */}
              {!listActs && <path className="topology-link-hit" d={d} />}
              <path className="topology-link-line" d={d} />
              {!unlabelled.has(edge.parent_id) && (
                <text className="rack-port" x={xp + 4} y={yp - 4}>{portText(edge.parent_port, x - xp - 8)}</text>
              )}
            </g>
          )
        })}
        {labelledMoves.map(({ move, lane }) => {
          const x = bodyRight + labelZone + lane * LANE_GAP
          const yc = ends.get(`${move.id}:${move.child_id}`)!
          const yp = ends.get(`${move.id}:${move.parent_id}`)!
          const [xc, xp] = [move.child_id, move.parent_id].map((id) => { const b = box(id); return b.x + b.w })
          const d = `M ${xc} ${yc} H ${x} V ${yp} H ${xp}`
          return (
            <g key={move.id} className="rack-proposal" data-proposal={move.id}>
              <title>{`Suggested, not observed: move ${nameOf(move.child_id)}\u2019s cable on ${nameOf(move.parent_id)} from ${move.from_port} to ${move.to_port}`}</title>
              <path className="rack-proposal-halo" d={d} />
              <path className="rack-proposal-line" d={d} />
              <circle className="rack-proposal-end" cx={xp + 3} cy={yp} r={2.5} />
              <text className="rack-proposal-port" x={xp + 4} y={yp - 4}>{moveText(move)}</text>
            </g>
          )
        })}
      </svg>
  )
  return (
    <figure className="rack-figure">
      {drawn.length > 0 && (
        <p className="rack-schematic-note">
          Lines are schematic: they show which devices are linked, not where a cable runs. A port name sits above its
          line at the parent device; ? when the link names no port.
          {unlabelled.size > 0 && ` A device with more links than its height can label has its port names in ${lists} only.`}
          {shortened > 0 && ` ${shortened === 1 ? 'One port name is' : `${decimal(shortened)} port names are`} shortened to fit; ${lists} has them in full.`}
          {listOnly > 0 && ` ${listOnly === 1 ? 'One suggested move is' : `${decimal(listOnly)} suggested moves are`} not drawn here (${scrolls ? 'on a narrow screen moves are not drawn' : 'there is no room to draw every move with its label without crowding the observed links, or its link is not drawn'}) and ${listOnly === 1 ? 'is' : 'are'} listed with the cable check only.`}
        </p>
      )}
      {scrolls && total > width
        ? (
          <>
            <p className="topology-note rack-scroll-hint" aria-hidden="true">Swipe or scroll sideways to see the whole drawing.</p>
            <div className="rack-drawing-scroll" tabIndex={0} role="region" aria-label="Rack drawing, scrolls sideways">{svg}</div>
          </>
        )
        : svg}
      <figcaption className="rack-legend">
        <span className="rack-legend-item"><span className="rack-swatch" aria-hidden="true" />Slot: position and height entered by an operator, not detected</span>
        {picture.removed.length > 0 && <span className="rack-legend-item"><span className="rack-swatch" data-removed="true" aria-hidden="true" />Device no longer adopted</span>}
        {(Object.keys(counts) as Confidence[]).map((confidence) => (
          <span key={confidence} className="rack-legend-item"><LineSample confidence={confidence} />{confidenceWords[confidence]} link</span>
        ))}
        {labelledMoves.length > 0 && (
          <span className="rack-legend-item rack-legend-proposal"><ProposalSample />Suggested move: advice, not an observed link</span>
        )}
        {heldBack > 0 && (
          <span className="rack-legend-item">
            {heldBack === 1 ? 'One link is' : `${decimal(heldBack)} links are`} not drawn while a slot it touches has a problem
            or no place yet; its port and confidence are in {lists}.
          </span>
        )}
      </figcaption>
    </figure>
  )
}

/**
 * For each slot, its column and how many columns its connected group of overlapping slots needs: [0, 1] for a slot
 * that overlaps none. Every slot in a group shares one column width, so no two boxes of the group can overlap.
 */
function slotColumns(slots: Array<{ node_id: string; position_u: number; height_u: number }>) {
  const ordered = [...slots].sort((a, b) => a.position_u - b.position_u)
  const out = new Map<string, [number, number]>()
  const overlaps = (a: typeof slots[number], b: typeof slots[number]) =>
    a.position_u <= b.position_u + b.height_u - 1 && b.position_u <= a.position_u + a.height_u - 1
  const column = new Map<string, number>()
  for (const slot of ordered) {
    const used = new Set(ordered.filter((other) => column.has(other.node_id) && overlaps(slot, other)).map((other) => column.get(other.node_id)))
    let c = 0
    while (used.has(c)) c++
    column.set(slot.node_id, c)
  }
  // Groups: slots joined by any chain of overlaps, in bottom-up order (a slot overlapping the group's highest top).
  let group: typeof ordered = []
  let groupTop = -Infinity
  const close = () => {
    const columns = Math.max(0, ...group.map((slot) => column.get(slot.node_id)!)) + 1
    group.forEach((slot) => out.set(slot.node_id, [column.get(slot.node_id)!, columns]))
  }
  for (const slot of ordered) {
    if (slot.position_u > groupTop) { close(); group = []; groupTop = -Infinity }
    group.push(slot)
    groupTop = Math.max(groupTop, slot.position_u + slot.height_u - 1)
  }
  close()
  return out
}

function linkWords(edge: TopologyEdge, nameOf: (id: string) => string) {
  return <><span className="rack-link-ends">{nameOf(edge.child_id)} to {nameOf(edge.parent_id)}</span>{' '}
    <span className="rack-link-port">{edge.parent_port ? edge.parent_port : 'port not reported'}</span></>
}

const notConsideredWords: Record<CablingProposals['not_considered'][number]['why'], (parent: string) => string> = {
  inferred: () => 'Inferred: only measured cables are judged',
  ambiguous: () => 'Ambiguous: never judged',
  pinned: () => 'Pinned by an operator: a statement, not a measurement',
  not_wired: () => 'Not a cable',
  no_port: () => 'The link names no port',
  shared_port: () => 'More than one neighbour was reported on this port, so the check could not confirm a single direct cable',
  not_recent: () => 'Not seen in the last 31 minutes: the reading behind it may have failed since',
  lldp_unconfirmed: (parent) => `${parent}\u2019s latest LLDP read failed, is more than 31 minutes old, or did not see this link on this port`,
  ports_unread: (parent) => `${parent} has no complete, fresh port read that lists this port`,
}

const leftOutWords: Record<CablingProposals['left_out'][number]['why'], (parent: string, detail: string) => string> = {
  vlans_unknown: (_, detail) => `No move is suggested: this port\u2019s configured VLANs cannot be shown to match another port\u2019s. ${detail}`,
  usage_unknown: (parent, detail) => `No move is suggested: whether ${parent}\u2019s other ports are in use cannot be told. ${detail}`,
  vlans_differ: (parent) => `No move is suggested: no matching VLAN configuration could be confirmed on a port of ${parent} that reads as free.`,
  needs_setting: (parent) => `No move is suggested: the only ports on ${parent} that read as free are switched off or in another bridge, so moving the cable there would first need a settings change.`,
  no_free_port: (parent, detail) => `No move is suggested: no other eligible port on ${parent} is available for this move. ${detail}`,
}

/** A port's configured VLANs in words, for a suggested move: both ports share them. */
function vlansWords(v: PortVLANs) {
  if (v.unfiltered) return `${v.bridge}, which filters no VLAN and has none configured, so no port in it is set apart by VLAN`
  const untagged = v.members.filter((m) => !m.tagged).map((m) => m.id)
  const tagged = v.members.filter((m) => m.tagged).map((m) => m.id)
  const parts = [
    untagged.length > 0 ? `VLAN ${untagged.join(', ')} untagged` : 'no untagged VLAN',
    ...(tagged.length > 0 ? [`VLAN ${tagged.join(', ')} tagged`] : []),
  ]
  return `${parts.join(', ')}${v.pvid > 0 ? `, PVID ${v.pvid}` : ''} in ${v.bridge}`
}

function ProposalSample() {
  return (
    <svg className="rack-proposal-sample" width="28" height="8" viewBox="0 0 28 8" aria-hidden="true" focusable="false">
      <line x1="1" y1="4" x2="23" y2="4" /><circle cx="25" cy="4" r="2.5" />
    </svg>
  )
}

/** The rows of a view whose link the map still draws as the same link (same ends, same port; a judged cable also
 *  still measured), and how many links differ: a row whose link changed or went, a link between racked devices
 *  the view never saw, a judged cable whose port the map now gives a second peer by Go's rule (a measured wired link
 *  or one with LLDP evidence from that parent, seen after the check's 31-minute cutoff), and a move whose destination
 *  port any current link or pin now names (an Internet uplink counts for the device at its child end, whose own port
 *  it names) or whose parent now has an observed wired link on a port the map could not name (which may be any port;
 *  a pin that names no port is an operator's statement, not an observation, and vetoes nothing). Any difference means
 *  the view is withheld as a whole until the cables are checked again; these are the controller's own vetoes
 *  (internal/api/cabling.go), applied to the cached view so it never outlives them. */
function currentCabling(view: CablingProposals, edges: TopologyEdge[], inside: TopologyEdge[]): { view: CablingProposals; changed: number } {
  const byID = new Map(edges.map((edge) => [String(edge.id), edge]))
  const since = view.at - CABLE_MAX_AGE_MS
  const measured = (edge: TopologyEdge) => edge.confidence === 'measured' && edge.ambiguities.length === 0
  const lldp = (edge: TopologyEdge) => edge.parent_device_id != null &&
    edge.evidence.some((e) => e.kind === 'lldp_neighbor' && e.source === LLDP_SOURCE && e.device_id === edge.parent_device_id)
  const same = (item: { edge_id: number; child_id: string; parent_id: string; port?: string }, judged: boolean) => {
    const edge = byID.get(String(item.edge_id))
    return !!edge && edge.child_id === item.child_id && edge.parent_id === item.parent_id && (edge.parent_port ?? '') === (item.port ?? '') &&
      (!judged || measured(edge))
  }
  const shared = (item: { child_id: string; parent_id: string; port?: string }) => edges.some((edge) =>
    edge.parent_id === item.parent_id && !!item.port && edge.parent_port === item.port && edge.child_id !== item.child_id &&
    (edge.last_seen ?? 0) > since && (measured(edge) && edge.medium === 'wired' || lldp(edge)))
  const seen = new Set([...view.checked_edges, ...view.not_considered.map((item) => item.edge_id)].map(String))
  const changed = view.moves.filter((item) => !same({ ...item, port: item.from_port }, true)).length +
    view.left_out.filter((item) => !same(item, true)).length +
    view.not_considered.filter((item) => !same(item, false)).length +
    view.checked_edges.filter((id) => { const edge = byID.get(String(id)); return !edge || !measured(edge) }).length +
    inside.filter((edge) => !seen.has(String(edge.id))).length +
    // Every judged cable, not only the faulty ones: a clean verdict on a port the map shows shared is withheld too
    // (moves and listed faults are among the judged cables).
    view.checked_edges.filter((id) => {
      const edge = byID.get(String(id))
      return !!edge && shared({ child_id: edge.child_id, parent_id: edge.parent_id, port: edge.parent_port })
    }).length +
    view.moves.filter((item) => edges.some((edge) => edge.parent_id === 'synthetic:internet'
      ? edge.child_id === item.parent_id && edge.parent_port === item.to_port
      : edge.parent_id === item.parent_id && (edge.parent_port === item.to_port ||
        !edge.parent_port && edge.medium !== 'wireless' && edge.confidence !== 'pinned'))).length
  return changed === 0 ? { view, changed } : { view: { ...view, moves: [], left_out: [], not_considered: [], incomplete: [] }, changed }
}

/** Why a view lists no faulty cable, in words: the status beside the toggle and the section both say it. */
function cablingEmpty(v: CablingProposals) {
  if (v.checked > 0 && v.incomplete.length > 0) {
    return `No port fault found in the checks that ran. Some checks were unavailable for ${plural(v.incomplete.length, 'cable')} (listed below).`
  }
  if (v.checked > 0) return `No port fault: ${v.checked === 1 ? 'the one measured cable checked shows' : `the ${decimal(v.checked)} measured cables checked show`} none at the last read.`
  if (v.not_considered.length === 0) return 'Nothing to check: the map has no link between two devices in this rack.'
  if (v.not_considered.every((item) => item.why === 'inferred' || item.why === 'ambiguous' || item.why === 'pinned')) {
    return 'No measured cables to check: every link in this rack is inferred, ambiguous or pinned, and only measured cables are judged.'
  }
  return 'Nothing to check: no measured cable in this rack has a confirmed link and a port read that can be judged.'
}

/** The open-state key of the "How cables are checked" disclosure; a move's key always holds a space. */
const BASIS_KEY = 'basis'

/**
 * The cable check as text (Phases 40 and 41): every suggested move, every measured cable with a port fault and why no
 * move is suggested, and the links that are not judged. The short caveat is beside the toggle and the full basis here.
 */
function CablingSection({ view, changed, error, nameOf, openFree, setOpenFree, focusedMove }: {
  view: CablingProposals | null
  changed: number
  error: string
  nameOf: (id: string) => string
  openFree: ReadonlySet<string>
  setOpenFree: (update: (prior: ReadonlySet<string>) => ReadonlySet<string>) => void
  focusedMove: RefObject<string | null>
}) {
  const faulty = view ? view.moves.length + view.left_out.length : 0
  // A recheck withholds the rows, so each move's "Why ... reads as free" disclosure is kept open by move (its cable
  // and destination) and reopens when the same move returns. Focus on one that the recheck (or a remount across the
  // phone width) removes goes to the section heading, and back to that disclosure when the same move returns, unless
  // focus has moved on since. The state lives in TopologyRack.
  const heading = useRef<HTMLHeadingElement>(null)
  const own = useRef<HTMLElement>(null)
  const moveKey = (move: CablingMove) => `${move.id} ${move.to_port}`
  useLayoutEffect(() => {
    const key = focusedMove.current
    if (key == null) return
    const active = document.activeElement
    const lost = active == null || active === document.body
    if (!lost && active !== heading.current) return
    const summary = [...(own.current?.querySelectorAll<HTMLElement>('[data-free-summary]') ?? [])]
      .find((el) => el.dataset.freeSummary === key)
    if (summary) summary.focus()
    else if (lost) heading.current?.focus()
  })
  return (
    <section ref={own} className="rack-proposals" aria-labelledby="rack-proposals-title">
      <h3 id="rack-proposals-title" ref={heading} tabIndex={-1}
        onBlur={(event) => { focusedMove.current = (event.relatedTarget as HTMLElement | null)?.dataset?.freeSummary ?? null }}>
        {CHECK_LABEL} <span className="rack-proposal-badge">Advice, not observed</span>
      </h3>
      {/* Kept open, and focus returned to it, across a remount at the phone width, as each move's disclosure is: its
          state rides in the same set under a key no move has. */}
      <details className="rack-proposal-basis" open={openFree.has(BASIS_KEY)}
        onToggle={(event) => {
          const open = event.currentTarget.open
          setOpenFree((prior) => {
            if (prior.has(BASIS_KEY) === open) return prior
            const next = new Set(prior)
            if (open) next.add(BASIS_KEY)
            else next.delete(BASIS_KEY)
            return next
          })
        }}>
        <summary data-free-summary={BASIS_KEY}
          onFocus={() => { focusedMove.current = BASIS_KEY }}
          onBlur={(event) => {
            const el = event.currentTarget
            if (event.relatedTarget) focusedMove.current = null
            else requestAnimationFrame(() => { if (el.isConnected) focusedMove.current = null })
          }}>
          How cables are checked
        </summary>
        <p>
          Only a measured cable between two devices in this rack is judged: one the parent&apos;s latest LLDP read, within
          the last 31 minutes, saw on that port; the only link that read or a measured link names on that port; and on a
          port the parent&apos;s last complete, current port read lists. Inferred, ambiguous and pinned links are never used.
          A fault is half duplex, a speed below the expected one (the owner&apos;s setting, else the highest in the last 7
          days) or a firing flapping rule, at that read; a check the reading could not make is listed, not passed.
        </p>
        <p>
          <strong>A move is suggested only within a bridge that filters no VLAN:</strong> netifd on the router (its
          network.device status) reports the bridge with VLAN filtering off and no VLAN configured, so no port in it is
          set apart by VLAN. That is the configuration, not a reading of the switch chip. On a bridge that filters VLANs no
          move is suggested: netifd&apos;s status does not show VLANs set on a port&apos;s own device or added while it
          runs, so two ports cannot be shown to match.
        </p>
        <p>
          <strong>&ldquo;Reads as free&rdquo; means only what the controller can read:</strong> the port is switched on
          with no link at its last complete port read, and the newest five-minute link record agrees; no link change in
          the last hour, no link in the last 24 hours, and no carrier recorded in the last 24 hours; the bridge&apos;s whole
          forwarding table was read on every topology cycle of the last 24 hours (the bridge list and both reads of every
          bridge answered, every address on a named port, no cycle missed) and none of those reads placed an address on
          this one, so no move is suggested in the first 24 hours after the controller starts or after a cycle breaks that run;
          no current, pinned or last-24-hour link names it; it is neither the WAN nor the upstream port, its port rules
          could be judged and none is firing on it, and the
          owner has not marked it to stay empty.
        </p>
        <p>
          Stock OpenWrt cannot prove a port is free: a cable to a switched-off device reads the same as an empty socket, so
          look at the port before moving a cable. Nothing here is saved or sent to a router.
        </p>
      </details>
      {error
        ? <p role="alert" className="rack-message rack-message-alert">The cables could not be checked ({error}). Nothing is shown.</p>
        : !view
          ? <p className="topology-note">Checking the measured cables…</p>
          : changed > 0
            ? (
              <p className="topology-note">
                The map has changed since the last check ({plural(changed, 'link')} differ), so nothing is shown until the
                cables are checked again.
              </p>
            )
            : (
              <>
                {view.moves.length > 0 && (
                  <>
                    <h4 className="rack-proposal-subhead">Suggested moves <span className="topology-count">{decimal(view.moves.length)}</span></h4>
                    <ul role="list" className="rack-link-list">
                      {view.moves.map((move) => (
                        <li key={move.id} className="rack-proposal-row" data-proposal={move.id}>
                          <span className="rack-proposal-sample-wrap" aria-hidden="true"><ProposalSample /></span>
                          <div className="rack-proposal-text">
                            <p><strong>Suggested, not observed:</strong> move {nameOf(move.child_id)}&apos;s cable on {nameOf(move.parent_id)} from{' '}
                              <span className="rack-link-port">{move.from_port}</span> to <span className="rack-link-port">{move.to_port}</span>.</p>
                            <ul role="list" className="rack-proposal-reasons">{move.reasons.map((reason) => <li key={reason}>{reason}</li>)}</ul>
                            <p className="rack-link-extra">
                              Both ports are configured with {vlansWords(move.vlans)} (configured, not observed).
                            </p>
                            <details className="rack-proposal-free" open={openFree.has(moveKey(move))}
                              onToggle={(event) => {
                                const open = event.currentTarget.open
                                setOpenFree((prior) => {
                                  if (prior.has(moveKey(move)) === open) return prior
                                  const next = new Set(prior)
                                  if (open) next.add(moveKey(move))
                                  else next.delete(moveKey(move))
                                  return next
                                })
                              }}>
                              <summary data-free-summary={moveKey(move)}
                                onFocus={() => { focusedMove.current = moveKey(move) }}
                                onBlur={(event) => {
                                  // Focus moved elsewhere, or a click left it on the page while this stays: forget it.
                                  // Only a disclosure the recheck removed keeps it.
                                  const el = event.currentTarget
                                  if (event.relatedTarget) focusedMove.current = null
                                  else requestAnimationFrame(() => { if (el.isConnected) focusedMove.current = null })
                                }}>
                                Why {move.to_port} reads as free
                              </summary>
                              <p>
                                At {move.to_port_read_at > 0 ? `its port read of ${dateTimeMs(move.to_port_read_at * 1000)}` : 'the last port read'}{' '}
                                {move.to_port} was switched on with no link, and the newest five-minute link record agrees. No link
                                change was seen on it in the last hour, no link in the last 24 hours, and no carrier was recorded in
                                the last 24 hours. The last forwarding-table read of {move.vlans.bridge} placed no address on it, and
                                no current, pinned or last-24-hour link names it. It is not the WAN or upstream port, and no port rule
                                is firing on it. A cable to a switched-off device reads the same: look at the port before moving
                                the cable.
                              </p>
                            </details>
                          </div>
                        </li>
                      ))}
                    </ul>
                  </>
                )}
                {view.left_out.length > 0 && (
                  <>
                    <h4 className="rack-proposal-subhead">Port faults with no suggested move <span className="topology-count">{decimal(view.left_out.length)}</span></h4>
                    <ul role="list" className="rack-link-list">
                      {view.left_out.map((item) => (
                        <li key={item.edge_id} className="rack-proposal-row">
                          <div className="rack-proposal-text">
                            <p>{nameOf(item.child_id)} to {nameOf(item.parent_id)} <span className="rack-link-port">{item.port}</span></p>
                            <ul role="list" className="rack-proposal-reasons">{item.reasons.map((reason) => <li key={reason}>{reason}</li>)}</ul>
                            <p className="rack-link-extra">{leftOutWords[item.why](nameOf(item.parent_id), item.detail ?? '').trim()}</p>
                          </div>
                        </li>
                      ))}
                    </ul>
                  </>
                )}
                {faulty === 0 && <p className="topology-note rack-proposal-empty">{cablingEmpty(view)}</p>}
                {view.incomplete.length > 0 && (
                  <>
                    <h4 className="rack-proposal-subhead">Checks the last reading could not make <span className="topology-count">{decimal(view.incomplete.length)}</span></h4>
                    <ul role="list" className="rack-link-list">
                      {view.incomplete.map((item) => (
                        <li key={item.edge_id} className="rack-proposal-row">
                          <div className="rack-proposal-text">
                            <p>{nameOf(item.child_id)} to {nameOf(item.parent_id)} <span className="rack-link-port">{item.port}</span></p>
                            <p className="rack-link-extra">Not read: {item.missing.join(', ')}. No fault is claimed or ruled out for these.</p>
                          </div>
                        </li>
                      ))}
                    </ul>
                  </>
                )}
                {view.not_considered.length > 0 && (
                  <>
                    <h4 className="rack-proposal-subhead">Links not judged <span className="topology-count">{decimal(view.not_considered.length)}</span></h4>
                    <ul role="list" className="rack-link-list">
                      {view.not_considered.map((item) => (
                        <li key={item.edge_id} className="rack-proposal-row">
                          <div className="rack-proposal-text">
                            <p>{nameOf(item.child_id)} to {nameOf(item.parent_id)}{' '}
                              <span className="rack-link-port">{item.port || 'port not reported'}</span></p>
                            <p className="rack-link-extra">{notConsideredWords[item.why](nameOf(item.parent_id))}</p>
                          </div>
                        </li>
                      ))}
                    </ul>
                  </>
                )}
              </>
            )}
    </section>
  )
}

function RackLists({ picture, nameOf, openLinkID, onShowLink, onShowNode, draft }: {
  picture: RackPicture
  nameOf: (id: string) => string
  openLinkID: string | null
  onShowLink: (id: string) => void
  onShowNode: (id: string) => void
  draft: boolean
}) {
  const row = (edge: TopologyEdge, extra?: string) => (
    <li key={edge.id}>
      <button type="button" className="rack-link-row" data-rack-link={String(edge.id)} aria-current={openLinkID === String(edge.id) || undefined} onClick={() => onShowLink(String(edge.id))}>
        <span className="rack-link-text">{linkWords(edge, nameOf)}{extra && <span className="rack-link-extra"> · {extra}</span>}</span>
        <span className="rack-link-meta"><Evidence confidence={edge.confidence} /><span>{mediumWords[edge.medium]}</span></span>
      </button>
    </li>
  )
  return (
    <div className="rack-lists">
      {picture.removed.length > 0 && !draft && (
        <p className="rack-removed-note" role="note">
          {picture.removed.length === 1 ? 'One slot holds' : `${decimal(picture.removed.length)} slots hold`} a device that is no longer adopted:{' '}
          {picture.removed.map((slot) => `${slot.label || slot.node_id} (${rackSpan(slot.position_u, slot.height_u)})`).join(', ')}.
          {' '}Its place is kept as entered, with no links: the map no longer has the device. Remove the slot in the editor if the device has left the rack.
        </p>
      )}
      {/* The drawing's slots as text: full names however narrow the screen, and each device's panel by keyboard. */}
      <section aria-labelledby="rack-slots-title">
        <h3 id="rack-slots-title">{draft ? 'Slots as typed' : 'Slots as entered'} <span className="topology-count">{decimal(picture.slots.length)}</span></h3>
        {picture.slots.length > 0 ? (
          <ul role="list" className="rack-link-list">
            {picture.slots.map(({ slot, node }) => {
              const text = (
                <>
                  <span className="rack-link-text">{node ? nameOf(slot.node_id) : `${slot.label || slot.node_id} · no longer adopted`}{node?.online === false && <span className="rack-link-extra"> · offline</span>}</span>
                  <span className="rack-link-meta">{rackSpan(slot.position_u, slot.height_u)} · entered, {plural(slot.height_u, 'U', 'U')}</span>
                </>
              )
              return (
                <li key={slot.node_id}>
                  {/* In a draft too, so the keyboard reaches what a click on the drawing's slot opens. */}
                  {node
                    ? <button type="button" className="rack-link-row" data-rack-node={slot.node_id} onClick={() => onShowNode(slot.node_id)}>{text}</button>
                    : <div className="rack-link-row rack-slot-item" data-removed={node ? undefined : 'true'}>{text}</div>}
                </li>
              )
            })}
          </ul>
        ) : <p className="topology-note">No device is placed in this rack.</p>}
      </section>
      <section aria-labelledby="rack-inside-title">
        <h3 id="rack-inside-title">Links in the rack <span className="topology-count">{decimal(picture.inside.length + picture.unplaced.length)}</span></h3>
        {picture.inside.length + picture.unplaced.length > 0
          ? <ul role="list" className="rack-link-list">
              {picture.inside.map(({ edge }) => row(edge))}
              {picture.unplaced.map((edge) => row(edge, 'Not drawn: a device in this link has no place in the rack yet'))}
            </ul>
          : <p className="topology-note">The map has no link between two devices in this rack.</p>}
      </section>
      {picture.leaving.length > 0 && (
        <section aria-labelledby="rack-leaving-title">
          <h3 id="rack-leaving-title">Links leaving the rack <span className="topology-count">{decimal(picture.leaving.length)}</span></h3>
          <p className="topology-note">Not drawn: one end is a device outside the rack, or the internet.</p>
          <ul role="list" className="rack-link-list">{picture.leaving.map(({ edge, outside }) => row(edge, `${nameOf(outside)} is outside the rack`))}</ul>
        </section>
      )}
      <p className="topology-note">Links to clients are on the map and in the table, not here.</p>
    </div>
  )
}

function RackEditor({ id, draft, devices, slotName, adopted, problems, hidden, problemSlots, nameInput, saving, canSave, unchanged, canRemove, confirmRemove,
  focusSlot, onFocused, addable, onUpdate, onUpdateSlot, onAdd, onRemoveSlot, onSave, onCancel, onAskRemove, onKeep, onRemove }: {
  id: string
  draft: RackDraft
  devices: TopologyNode[]
  slotName: (slot: { node_id: string; label: string }) => string
  adopted: ReadonlySet<string>
  /** The problems to show now: those about what was touched, or all once Save was pressed. */
  problems: RackProblem[]
  /** Problems about fields not touched yet: Save shows them. */
  hidden: number
  problemSlots: ReadonlySet<number>
  nameInput: RefObject<HTMLInputElement | null>
  saving: boolean
  canSave: boolean
  unchanged: boolean
  canRemove: boolean
  confirmRemove: boolean
  /** A row to focus once drawn (by key), or the Add button. */
  focusSlot: number | 'add' | null
  onFocused: () => void
  addable: boolean
  onUpdate: (change: Partial<RackDraft>) => void
  onUpdateSlot: (index: number, change: Partial<DraftSlot>) => void
  onAdd: () => void
  onRemoveSlot: (index: number) => void
  onSave: () => void
  onCancel: () => void
  onAskRemove: () => void
  onKeep: () => void
  onRemove: () => void
}) {
  const form = useRef<HTMLFormElement>(null)
  const addButton = useRef<HTMLButtonElement>(null)
  const heightInput = useRef<HTMLInputElement>(null)
  const askButton = useRef<HTMLButtonElement>(null)
  const keepButton = useRef<HTMLButtonElement>(null)
  const cancelButton = useRef<HTMLButtonElement>(null)
  // Opening the confirmation removes its trigger, so focus goes to Keep it; closing it (Keep it, or a failed
  // removal) removes the focused button, so focus returns to Remove rack…, or Cancel if that is gone.
  const confirmed = useRef(confirmRemove)
  useEffect(() => {
    if (confirmed.current === confirmRemove) return
    confirmed.current = confirmRemove
    requestAnimationFrame(() => {
      if (confirmRemove) keepButton.current?.focus()
      else if (document.activeElement === document.body || !document.activeElement?.isConnected) (askButton.current ?? cancelButton.current)?.focus()
    })
  }, [confirmRemove])
  useEffect(() => {
    if (focusSlot == null) return
    // With every adopted device placed, Add stays disabled after a removal: focus goes to the rack height instead.
    const target = focusSlot === 'add'
      ? addButton.current?.disabled ? heightInput.current : addButton.current
      : form.current?.querySelector<HTMLElement>(`[data-slot-key="${focusSlot}"] select, [data-slot-key="${focusSlot}"] input`)
    target?.focus()
    onFocused()
  }, [focusSlot, onFocused])

  // A problem is written beside the fields it is about, and each field points only to the problems about it.
  const nameProblems = problems.filter((problem) => problem.field === 'name')
  const heightProblems = problems.filter((problem) => problem.field === 'height')
  const messageID = (key: string, at: number) => `${id}-${key}-problem-${at}`
  const noteID = (key: string, list: RackProblem[]) => list.length > 0 ? list.map((_, at) => messageID(key, at)).join(' ') : undefined
  const note = (key: string, list: RackProblem[]) => list.length > 0
    ? <p className="rack-field-problem">{list.map((problem, at) => <span key={at} id={messageID(key, at)}>{at > 0 && ' '}{problem.message}</span>)}</p>
    : null
  const reviewProblems = () => form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
  return (
    <form ref={form} className="rack-editor" aria-labelledby={`${id}-editor`} onSubmit={(event) => { event.preventDefault(); onSave() }} noValidate>
      <h3 id={`${id}-editor`}>Edit rack</h3>
      <p className="topology-note">
        Type what is in the rack: the controller cannot detect it. U1 is the bottom of the rack; a slot is given by its
        lowest U and its height. Saving changes the drawing for everyone on this site and changes no router.
      </p>
      <div className="rack-editor-fields">
        <div className="rack-field-group rack-field-name">
          <label className="rack-field">
            <span>Rack name</span>
            <input ref={nameInput} value={draft.name} maxLength={RACK_NAME_MAX * 2} aria-invalid={nameProblems.length > 0 || undefined} disabled={saving}
              aria-describedby={noteID('name', nameProblems)} onChange={(event) => onUpdate({ name: event.target.value })} />
          </label>
          {note('name', nameProblems)}
        </div>
        <div className="rack-field-group">
          <label className="rack-field rack-field-number">
            <span>Rack height (U)</span>
            <input ref={heightInput} value={draft.height_u} inputMode="numeric" placeholder="e.g. 42" aria-invalid={heightProblems.length > 0 || undefined} disabled={saving}
              aria-describedby={noteID('height', heightProblems)} onChange={(event) => onUpdate({ height_u: event.target.value })} />
          </label>
          {note('height', heightProblems)}
        </div>
      </div>
      {/* Locked while a write is pending: what is typed meanwhile would not be in what was sent. */}
      <fieldset className="rack-slots">
        <legend>Devices in the rack</legend>
        {draft.slots.length === 0 && <p className="topology-note">No device is placed yet.</p>}
        <ol className="rack-slot-rows">
          {draft.slots.map((slot, index) => {
            const label = slotName(slot)
            const choices = devices.filter((node) => node.id === slot.node_id || !draft.slots.some((other) => other.node_id === node.id))
            const mine = problems.filter((problem) => problem.slots.includes(index))
            // Each control is marked, and points to the row's problems, only when one of them concerns it.
            const bad = (name: 'device' | 'position' | 'size') => mine.some((problem) => partConcerns(problem.part, name))
            const rowKey = `slot-${slot.key}`
            const about = (name: 'device' | 'position' | 'size') => mine.flatMap((problem, at) => partConcerns(problem.part, name) ? [messageID(rowKey, at)] : []).join(' ') || undefined
            const control = (name: 'device' | 'position' | 'size') => ({ 'aria-invalid': bad(name) || undefined, 'aria-describedby': about(name), disabled: saving })
            return (
              <li key={slot.key} className="rack-slot-row" data-slot-key={slot.key} data-problem={problemSlots.has(index) || undefined}>
                {adopted.has(slot.node_id) || !slot.node_id ? (
                  <label className="rack-field rack-field-device">
                    <span>Device</span>
                    <select value={slot.node_id} {...control('device')}
                      onChange={(event) => onUpdateSlot(index, { node_id: event.target.value, label: '' })}>
                      {choices.map((node) => <option key={node.id} value={node.id}>{node.online === false ? `${node.name} (offline)` : node.name}</option>)}
                    </select>
                  </label>
                ) : (
                  <div className="rack-field rack-field-device">
                    <span>Device</span>
                    <span className="rack-removed-device">{label}</span>
                  </div>
                )}
                <label className="rack-field rack-field-number">
                  <span>Bottom U</span>
                  <input value={slot.position_u} inputMode="numeric" {...control('position')}
                    aria-label={`Bottom U of ${label}`} onChange={(event) => onUpdateSlot(index, { position_u: event.target.value })} />
                </label>
                <label className="rack-field rack-field-number">
                  <span>Slot height (U)</span>
                  <input value={slot.height_u} inputMode="numeric" {...control('size')}
                    aria-label={`Slot height in U of ${label}`} onChange={(event) => onUpdateSlot(index, { height_u: event.target.value })} />
                </label>
                <button type="button" className="topology-tool rack-slot-remove" aria-label={`Remove ${label} from the rack`} disabled={saving} onClick={() => onRemoveSlot(index)}>Remove</button>
                {note(rowKey, mine)}
              </li>
            )
          })}
        </ol>
        <button ref={addButton} type="button" className="topology-tool" disabled={!addable || saving} onClick={onAdd}>Add a device</button>
        {!addable && devices.length > 0 && <span className="topology-note"> Every adopted device is placed.</span>}
      </fieldset>
      <div aria-live="polite">
        {problems.length > 0 ? (
          <div className="rack-problems">
            <strong>{problems.length === 1 ? 'This rack cannot be saved yet:' : `This rack cannot be saved yet (${decimal(problems.length)} problems):`}</strong>
            <ul>{problems.map((problem, index) => <li key={index}>{problem.message}</li>)}</ul>
          </div>
        ) : hidden > 0 && <p className="topology-note">Give the rack a name and a height, and each device its bottom U and slot height, then save.</p>}
      </div>
      <div className="rack-editor-actions">
        {/* Once a problem is shown, Save cannot act: Review problems takes the operator to the first field with one. */}
        <Button kind="primary" type="submit" disabled={!canSave || saving || problems.length > 0}>{saving ? 'Saving…' : 'Save rack'}</Button>
        {problems.length > 0 && <Button onClick={reviewProblems} disabled={saving}>Review problems</Button>}
        <Button ref={cancelButton} onClick={onCancel} disabled={saving}>Cancel</Button>
        {unchanged && problems.length === 0 && <span className="topology-note">Nothing has changed yet.</span>}
        {canRemove && !confirmRemove && <span className="rack-editor-end"><Button ref={askButton} onClick={onAskRemove} disabled={saving}>Remove rack…</Button></span>}
      </div>
      {confirmRemove && (
        <div className="rack-confirm" role="group" aria-label="Remove the rack">
          <span>Remove the rack for everyone on this site? The devices and the map are not changed.</span>
          <Button kind="primary" onClick={onRemove} disabled={saving}>Remove rack</Button>
          <Button ref={keepButton} onClick={onKeep} disabled={saving}>Keep it</Button>
        </div>
      )}
    </form>
  )
}
