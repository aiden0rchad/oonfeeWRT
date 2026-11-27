import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { RefObject } from 'react'
import { api, ApiError } from '../lib/api'
import type { CablingProposals, Rack, RackLayout, RackLayoutConflict, TopologyEdge, TopologyNode } from '../lib/api'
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
const RIGHT_PAD = 12
const DEFAULT_WIDTH = 640
const RACK_BODY_MAX = 560
/** Below this width the rack lists come first and the drawing is drawn at this width, scrolling, when asked for. */
const PHONE_WIDTH = 480

const plural = (count: number, one: string, many = `${one}s`) => `${decimal(count)} ${count === 1 ? one : many}`

function rackConflict(body: unknown): RackLayout | null {
  const conflict = body as Partial<RackLayoutConflict> | undefined
  return conflict?.code === 'rack_changed' && conflict.layout && typeof conflict.layout.revision === 'number' ? conflict.layout : null
}

function cut(text: string, room: number, charWidth = CHAR_W) {
  const chars = Math.max(3, Math.floor(room / charWidth))
  return text.length > chars ? `${text.slice(0, chars - 1)}\u2026` : text
}

export function TopologyRack({ nodes, edges, disputed, nameOf, canEdit, editReason, openLinkID, reloadKey, snapshotAt, onShowLink, onShowNode, onLinkOrder }: {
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
  /** The map snapshot's time: a new snapshot reads the rack again too. */
  snapshotAt: number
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
  const [cabling, setCabling] = useState<{ revision: number; view: CablingProposals; expiresAt: number | null } | null>(null)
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
        const { proposals, ...rest } = await withRetry(() => api.rackWithProposals(signal))
        if (!current()) return
        setLayout(rest)
        cablingChecked.current = true
        // No cable checked means no reading to go stale: the map's own re-read is then the only refresh. A checked
        // view always has time left when worked out; one with none, or one that ran out on the way, is withheld at once.
        const life = proposals.valid_until - proposals.at
        setCabling({ revision: rest.revision, view: proposals,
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
  useEffect(() => { void load() }, [load, reloadKey, snapshotAt])
  useEffect(() => () => rackRead.current.abort?.abort(), [])
  const toggleProposals = () => {
    rackRead.current.n++
    rackRead.current.abort?.abort()
    cablingChecked.current = false
    setProposalsOn(!proposalsOn)
    setCabling(null)
    setCablingError('')
  }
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
    (cabling.expiresAt == null || cabling.expiresAt > Date.now())
    ? currentCabling(cabling.view, edges, picture.inside.map(({ edge }) => edge)) : null
  const phone = width < PHONE_WIDTH
  const proposalStatus = !proposalsOn || cablingError ? ''
    : !proposalView ? (cablingChecked.current ? 'Rechecking against the latest readings…' : 'Checking the measured cables…')
      : proposalView.changed > 0 ? 'Rechecking: the map has changed since the last check.'
        : proposalView.view.left_out.length > 0
          ? `${plural(proposalView.view.left_out.length, 'measured cable')} with a port fault. No move is proposed: which VLANs each port carries cannot be read.`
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
                <span className="rack-proposal-toggle-box" aria-hidden="true" />Proposed cabling
              </button>
            )}
            <button ref={editButton} type="button" className="topology-tool" disabled={!canEdit} onClick={startEditing}
              aria-describedby={canEdit ? undefined : `${id}-access`}>{layout.rack ? 'Edit rack' : 'Enter a rack'}</button>
            {layout.rack && (
              <span id={`${id}-proposal-hint`} className="topology-note rack-proposal-hint">
                {proposalsOn
                  ? <>
                    <span className="rack-proposal-caveat">
                      Advice, not observations. No move to another port is proposed and no port is called free: which VLANs
                      each port carries cannot be read, and an empty-looking socket can hold a cable to a switched-off device.
                    </span>
                    <span role="status" aria-live="polite">{proposalStatus}</span>
                  </>
                  : 'Off: nothing is worked out or shown. It is off again each time the rack is opened.'}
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
              {proposalsOn && <CablingSection view={proposalView?.view ?? null} changed={proposalView?.changed ?? 0} error={cablingError} nameOf={nameOf} />}
              <RackLists picture={picture} nameOf={nameOf} openLinkID={openLinkID} onShowLink={onShowLink} onShowNode={onShowNode} draft={shown.draft} />
              <div>
                <button type="button" className="topology-tool" aria-expanded={drawingAsked} onClick={() => setDrawingAsked(!drawingAsked)}>
                  {drawingAsked ? 'Hide the drawing' : 'Show the drawing'}
                </button>
              </div>
            </>
          )}
          {(!phone || shown.draft || drawingAsked) && (
            <RackDrawing rack={shown.rack} picture={picture} width={phone ? PHONE_WIDTH : width} nameOf={nameOf}
              problems={shown.draft ? problemSlotNodes(draft!, problemSlots) : new Set()}
              disputed={disputed} openLinkID={openLinkID} onShowLink={onShowLink} onShowNode={onShowNode} scrolls={phone} />
          )}
          {(!phone || shown.draft) && (
            <>
              {proposalsOn && !shown.draft && (
                <CablingSection view={proposalView?.view ?? null} changed={proposalView?.changed ?? 0} error={cablingError} nameOf={nameOf} />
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

function RackDrawing({ rack, picture, width, nameOf, problems, disputed, openLinkID, onShowLink, onShowNode, scrolls }: {
  rack: Rack
  picture: RackPicture
  width: number
  nameOf: (id: string) => string
  problems: ReadonlySet<string>
  disputed: ReadonlySet<string>
  openLinkID: string | null
  onShowLink: (id: string) => void
  onShowNode: (id: string) => void
  /** On a phone only the SVG scrolls sideways, in its own frame; the note and legend wrap at the screen's width. */
  scrolls: boolean
}) {
  // In a draft, a link that touches a slot with a problem is listed only: its slot may be drawn squeezed beside
  // another, and a line from it could run through its neighbour.
  const drawn = picture.inside.filter(({ edge }) => !problems.has(edge.child_id) && !problems.has(edge.parent_id))
  const heldBack = picture.inside.length - drawn.length + picture.unplaced.length
  const lanes = drawn.reduce((most, link) => Math.max(most, link.lane + 1), 0)
  // Room beside the rack for the longest parent port in full, as far as the width allows with a readable rack body.
  const longest = drawn.reduce((most, { edge }) => Math.max(most, (edge.parent_port || '?').length), 0)
  const labelZone = Math.max(LABEL_ZONE, Math.min(Math.ceil(longest * PORT_CHAR_W) + 12, width - GUTTER - 140 - lanes * LANE_GAP - RIGHT_PAD))
  const channel = lanes > 0 ? labelZone + lanes * LANE_GAP + RIGHT_PAD : RIGHT_PAD
  // As wide as a rack reads on screen: wider rows put the cable channel far from the names it joins.
  const body = Math.max(140, Math.min(RACK_BODY_MAX, width - GUTTER - channel))
  const total = GUTTER + body + channel
  const bodyRight = GUTTER + body
  const slotOf = new Map(picture.slots.map(({ slot }) => [slot.node_id, slot]))

  // The link ends on each device, highest other end first, so links to higher devices leave nearer its top.
  const byDevice = new Map<string, Array<{ key: string; other: number }>>()
  const middle = (id: string) => {
    const slot = slotOf.get(id)!
    return slot.position_u + slot.height_u / 2
  }
  for (const { edge } of drawn) {
    for (const [end, other] of [[edge.child_id, edge.parent_id], [edge.parent_id, edge.child_id]] as const) {
      const list = byDevice.get(end) ?? []
      list.push({ key: `${edge.id}:${end}`, other: middle(other) })
      byDevice.set(end, list)
    }
  }
  // A U is drawn taller when a device's ends would otherwise sit closer than END_GAP, with LABEL_TOP above the first
  // end for its port name, up to U_HEIGHT_MAX. A device whose ends still do not fit has its port names in the lists
  // below only, rather than names that could be read against the wrong line.
  const block = (count: number) => LABEL_TOP + (count - 1) * END_GAP + END_BOTTOM
  const unit = Math.min(U_HEIGHT_MAX, Math.max(U_HEIGHT, ...[...byDevice].map(([device, list]) =>
    Math.ceil((block(list.length) + 6) / slotOf.get(device)!.height_u))))
  const height = rack.height_u * unit
  const top = (position: number, size: number) => (rack.height_u - (position + size - 1)) * unit

  // Overlapping slots (only a draft can have them) share the width side by side, so both stay readable; a link
  // leaves from its own slot's right edge.
  const columnOf = slotColumns(picture.slots.map(({ slot }) => slot))
  const box = (id: string) => {
    const [column, columns] = columnOf.get(id) ?? [0, 1]
    // Many overlapping draft slots share one row: each keeps a sliver rather than a zero or negative width.
    const w = Math.max(4, (body - 8 - (columns - 1) * 4) / columns)
    return { x: GUTTER + 4 + column * (w + 4), w }
  }
  const ends = new Map<string, number>()
  const unlabelled = new Set<string>()
  for (const [device, list] of byDevice) {
    const slot = slotOf.get(device)!
    const y0 = top(slot.position_u, slot.height_u) + 3
    const room = slot.height_u * unit - 6
    list.sort((a, b) => b.other - a.other)
    if (room < block(list.length)) {
      unlabelled.add(device)
      list.forEach((end, index) => ends.set(end.key, y0 + (room * (index + 1)) / (list.length + 1)))
      continue
    }
    // The ends as one block, centred in the slot: the first has its port name's height above it.
    const start = y0 + (room - block(list.length)) / 2 + LABEL_TOP
    list.forEach((end, index) => ends.set(end.key, start + index * END_GAP))
  }

  const counts: Partial<Record<Confidence, number>> = {}
  drawn.forEach(({ edge }) => { counts[edge.confidence] = (counts[edge.confidence] ?? 0) + 1 })
  const portText = (port: string | undefined, room: number) => port ? cut(port, room, PORT_CHAR_W) : '?'
  const shortened = drawn.filter(({ edge, lane }) => !unlabelled.has(edge.parent_id) && edge.parent_port &&
    portText(edge.parent_port, bodyRight + labelZone + lane * LANE_GAP - (box(edge.parent_id).x + box(edge.parent_id).w) - 8) !== edge.parent_port).length
  // On a phone the lists come before the drawing, so nothing here says "below".
  const lists = scrolls ? 'the link list' : 'the list below'
  const summary = `${rack.name}, ${rack.height_u} U, as entered: ${picture.slots.map(({ slot, node }) =>
    `${node ? nameOf(slot.node_id) : `${slot.label} (no longer adopted)`} at ${rackSpan(slot.position_u, slot.height_u)}`).join('; ') || 'no devices'}. ` +
    `${plural(picture.inside.length, 'link')} between devices in the rack, listed ${scrolls ? 'in the link list' : 'below'}.`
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
        {picture.slots.map(({ slot, node }) => {
          const y = top(slot.position_u, slot.height_u)
          const h = slot.height_u * unit
          const { x, w } = box(slot.node_id)
          const room = w - 8
          const span = rackSpan(slot.position_u, slot.height_u)
          const tag = room > 220 ? `${span} · entered` : span
          const name = node ? nameOf(slot.node_id) : `${slot.label || slot.node_id} · no longer adopted`
          const state = node && node.online === false ? ' · offline' : ''
          const nameRoom = room - tag.length * CHAR_W - 12
          return (
            <g key={slot.node_id} className="rack-slot" data-removed={node ? undefined : 'true'} data-problem={problems.has(slot.node_id) || undefined}
              onClick={node ? () => onShowNode(slot.node_id) : undefined}>
              <title>{`${name}${state}, ${span}: position and height entered by an operator`}</title>
              <rect className="rack-slot-box" x={x} y={y + 2} width={w} height={h - 4} rx={3} />
              {!node && <rect className="rack-slot-hatch" x={x} y={y + 2} width={w} height={h - 4} rx={3} fill="url(#rack-hatch)" />}
              <text className="rack-slot-name" x={x + 8} y={y + h / 2} dominantBaseline="central">{cut(name + state, nameRoom)}</text>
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
              onClick={() => onShowLink(String(edge.id))}>
              <title>{label}</title>
              <path className="topology-link-hit" d={d} />
              <path className="topology-link-line" d={d} />
              {!unlabelled.has(edge.parent_id) && (
                <text className="rack-port" x={xp + 4} y={yp - 4}>{portText(edge.parent_port, x - xp - 8)}</text>
              )}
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
        </p>
      )}
      {scrolls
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
  shared_port: () => 'Another measured link names the same port, so neither can be a direct cable',
  not_recent: () => 'Not seen in the last 31 minutes: the reading behind it may have failed since',
  lldp_unconfirmed: (parent) => `${parent}\u2019s latest LLDP read failed, is more than 31 minutes old, or did not see this link on this port`,
  ports_unread: (parent) => `${parent} has no complete, fresh port read that lists this port`,
}

const leftOutWords: Record<CablingProposals['left_out'][number]['why'], (parent: string, child: string) => string> = {
  site_vlans: () => 'No move is proposed: this site\u2019s networks use VLANs, and which VLANs each port carries cannot be read.',
  device_vlans: (parent) => `No move is proposed: ${parent}\u2019s last port read shows a VLAN device on this bridge, or no current device list to tell, and which VLANs each port carries cannot be read.`,
  vlans_unread: (parent, child) => `No move is proposed: ${parent} shows no sign of VLANs, but VLANs set inside a bridge leave no trace the controller can read, so another port could put ${child} on another network.`,
}

/** The rows of a view whose link the map still draws as the same link (same ends, same port; a judged cable also
 *  still measured), and how many links differ: a row whose link changed or went, and a link between racked devices
 *  the view never saw. Any difference means the view is withheld as a whole until the cables are checked again. */
function currentCabling(view: CablingProposals, edges: TopologyEdge[], inside: TopologyEdge[]): { view: CablingProposals; changed: number } {
  const byID = new Map(edges.map((edge) => [String(edge.id), edge]))
  const measured = (edge: TopologyEdge) => edge.confidence === 'measured' && edge.ambiguities.length === 0
  const same = (item: { edge_id: number; child_id: string; parent_id: string; port?: string }, judged: boolean) => {
    const edge = byID.get(String(item.edge_id))
    return !!edge && edge.child_id === item.child_id && edge.parent_id === item.parent_id && (edge.parent_port ?? '') === (item.port ?? '') &&
      (!judged || measured(edge))
  }
  const seen = new Set([...view.checked_edges, ...view.not_considered.map((item) => item.edge_id)].map(String))
  const changed = view.left_out.filter((item) => !same(item, true)).length +
    view.not_considered.filter((item) => !same(item, false)).length +
    view.checked_edges.filter((id) => { const edge = byID.get(String(id)); return !edge || !measured(edge) }).length +
    inside.filter((edge) => !seen.has(String(edge.id))).length
  return changed === 0 ? { view, changed } : { view: { ...view, left_out: [], not_considered: [], incomplete: [] }, changed }
}

/** Why a view lists no faulty cable, in words: the status beside the toggle and the section both say it. */
function cablingEmpty(v: CablingProposals) {
  if (v.checked > 0 && v.incomplete.length > 0) {
    return `No port fault in the checks that could be made: ${plural(v.incomplete.length, 'cable')} had a reading that lacked some of them (listed below the faults).`
  }
  if (v.checked > 0) return `No port fault: ${v.checked === 1 ? 'the one measured cable checked shows' : `the ${decimal(v.checked)} measured cables checked show`} none at the last read.`
  if (v.not_considered.length === 0) return 'Nothing to check: the map has no link between two devices in this rack.'
  if (v.not_considered.every((item) => item.why === 'inferred' || item.why === 'ambiguous' || item.why === 'pinned')) {
    return 'No measured cables to check: every link in this rack is inferred, ambiguous or pinned, and only measured cables are judged.'
  }
  return 'Nothing to check: no measured cable in this rack has a confirmed link and a port read that can be judged.'
}

/**
 * The proposed cabling as text (Phase 40): every measured cable with a port fault and why no move is proposed, and
 * the links that are not judged. The short caveat is beside the toggle and the full basis here.
 */
function CablingSection({ view, changed, error, nameOf }: {
  view: CablingProposals | null
  changed: number
  error: string
  nameOf: (id: string) => string
}) {
  // The disclosure stays mounted while the toggle is on, so a recheck neither closes it nor takes focus from it.
  return (
    <section className="rack-proposals" aria-labelledby="rack-proposals-title">
      <h3 id="rack-proposals-title">
        Proposed cabling <span className="rack-proposal-badge">Advice, not observed</span>
      </h3>
      <details className="rack-proposal-basis">
        <summary>How cables are checked</summary>
        <p>
          Only a measured cable between two devices in this rack is judged: one the parent&apos;s latest LLDP read, within
          the last 31 minutes, saw on that port; the only link that read or a measured link names on that port; and on a
          port the parent&apos;s last complete, current port read lists. Inferred, ambiguous and pinned links are never used.
          A fault is half duplex, a speed below the expected one (the owner&apos;s setting, else the highest in the last 7
          days) or a firing flapping rule, at that read; a check the reading could not make is listed, not passed.
        </p>
        <p>
          <strong>No move to another port is ever proposed.</strong> A move is safe only if both ports carry the same
          VLANs, and stock OpenWrt does not show that to the controller: VLANs set inside a bridge leave no trace in
          what it reads, and a port can be alone in its own VLAN. For the same reason no port is called free, and
          stock interfaces cannot prove one is: a cable to a switched-off device reads the same as an empty socket.
        </p>
        <p>Check the switch&apos;s VLAN settings and look at the port before moving a cable. Nothing here is saved or sent to a router.</p>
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
                {view.left_out.length > 0
                  ? (
                    <>
                      <h4 className="rack-proposal-subhead">Measured cables with a port fault <span className="topology-count">{decimal(view.left_out.length)}</span></h4>
                      <ul role="list" className="rack-link-list">
                        {view.left_out.map((item) => (
                          <li key={item.edge_id} className="rack-proposal-row">
                            <div className="rack-proposal-text">
                              <p>{nameOf(item.child_id)} to {nameOf(item.parent_id)} <span className="rack-link-port">{item.port}</span></p>
                              <ul role="list" className="rack-proposal-reasons">{item.reasons.map((reason) => <li key={reason}>{reason}</li>)}</ul>
                              <p className="rack-link-extra">{leftOutWords[item.why](nameOf(item.parent_id), nameOf(item.child_id))}</p>
                            </div>
                          </li>
                        ))}
                      </ul>
                    </>
                  )
                  : <p className="topology-note rack-proposal-empty">{cablingEmpty(view)}</p>}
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
