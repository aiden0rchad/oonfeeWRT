import type { ReactNode } from 'react'
import './Insights.css'

/** One 4.10 state line for the Insights tabs: a dot, the sentence and, where there is one, the way forward. */
export function StateLine({ tone, onRetry, children }: { tone: 'warning' | 'critical'; onRetry?: () => void; children: ReactNode }) {
  return (
    <p className="insights-state" role="alert">
      <span className="insights-dot" data-tone={tone} aria-hidden="true" />
      <span>{children}</span>
      {onRetry && <button type="button" className="insights-text-button" onClick={onRetry}>Retry</button>}
    </p>
  )
}
