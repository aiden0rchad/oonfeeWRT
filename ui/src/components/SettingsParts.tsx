import type React from 'react'
import { DetailsPopover } from './ui'

/** A heading, an optional one-line description and a hairline above it: the whole of a "card" now. */
export function Group({
  title, description, actions, anchor, children,
}: {
  title: React.ReactNode
  description?: React.ReactNode
  actions?: React.ReactNode
  anchor?: string
  children: React.ReactNode
}) {
  return (
    <section className="settings-group" data-setting={anchor}>
      <div className="settings-group-header">
        <h2 className="settings-group-title">{title}</h2>
        {actions != null && <div className="settings-group-actions">{actions}</div>}
      </div>
      {description != null && <div className="settings-group-description">{description}</div>}
      <div className="settings-group-body">{children}</div>
    </section>
  )
}

/** A label at the left, the control at the right, help under it. */
export function Row({ label, anchor, help, children }: { label: string; anchor?: string; help?: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="settings-row" data-setting={anchor}>
      <div className="settings-row-label">{label}</div>
      <div className="settings-row-control">
        {children}
        {help != null && <div className="settings-row-help">{help}</div>}
      </div>
    </div>
  )
}

/** "Why?" after a one-line caveat: the full text in a nonmodal popover. Never used for a safety notice of the apply flow. */
export function Why({ label, title, children }: { label: string; title: string; children: React.ReactNode }) {
  return (
    <DetailsPopover triggerLabel="Why?" triggerAriaLabel={label} openTriggerAriaLabel={label} title={title}
      className="settings-why" panelClassName="settings-why-panel">
      {children}
    </DetailsPopover>
  )
}

/** Long explanatory text behind one quiet line. Closed by default; never used for an acknowledgement or a blocking condition. */
export function Disclosure({ summary, children }: { summary: string; children: React.ReactNode }) {
  return (
    <details className="settings-disclosure">
      <summary>{summary}</summary>
      <div className="settings-disclosure-body">{children}</div>
    </details>
  )
}

/**
 * The first cell of a job history row (Diagnostics, Backup and restore): the state and age, one quiet line of facts
 * (size, expiry), and, when there is one, the detail: a failure's reason in full, wrapping, with its phase. One cell
 * carries all of it, so no width between 320 and 1440 px can hide the expiry or the reason.
 */
export function HistorySubject({ state, age, facts, detail, failed }: {
  state: string
  age: React.ReactNode
  facts: React.ReactNode
  detail?: string
  failed?: boolean
}) {
  return (
    <span className="history-subject">
      <span className="history-line"><span data-job-state={state}>{state}</span><span className="settings-history-age"> · {age}</span></span>
      <span className="history-meta">{facts}</span>
      {detail ? <span className={failed ? 'history-reason' : 'history-meta'}>{detail}</span> : null}
    </span>
  )
}
