import { useEffect, useRef, type ReactNode } from 'react'
import type { AccessResult, BackupHealth, Health, Replication, SupportReport } from './api'
import { headline, quorumHeadline, supportHeadline } from './api'

export function HealthBadge({ health }: { health: Health | string }) {
  return <span className={`badge health-${String(health).toLowerCase()}`}>{health}</span>
}

const backupGlyph = { ok: '✓', warning: '!', critical: '✖' } as const

// BackupBadge shows a cluster's backup health level, with the most
// important finding as its tooltip.
export function BackupBadge({ health }: { health?: BackupHealth }) {
  if (!health) return <span className="muted">–</span>
  return (
    <span className={`badge backup-${health.level}`} title={headline(health)}>
      {backupGlyph[health.level]} {health.level}
    </span>
  )
}

const supportGlyph: Record<string, string> = { ok: '✓', warning: '!', critical: '✖', unknown: '?' }

export function SupportBadge({ report }: { report?: SupportReport }) {
  if (!report) return <span className="muted">–</span>
  return (
    <span className={`badge support-${report.level}`} title={supportHeadline(report)}>
      {supportGlyph[report.level]} {report.level}
    </span>
  )
}

// ReplicationBadge shows whether every standby can take over: diverged
// instances and the failover quorum. The tooltip says why.
export function ReplicationBadge({ r }: { r?: Replication }) {
  if (!r) return <span className="muted">–</span>
  const text = r.level === 'ok' ? (r.quorum ? 'quorum ok' : 'ok') : r.quorum && (r.quorum.empty || !r.quorum.failoverAllowed) ? 'blocked' : r.diverged.length > 0 ? `${r.diverged.length} diverged` : r.level
  const tip = r.problems.length > 0 ? r.problems.join('\n') : `Failover quorum ${quorumHeadline(r.quorum)}; no diverged instances`
  return (
    <span className={`badge support-${r.level}`} title={tip}>
      {supportGlyph[r.level]} {text}
    </span>
  )
}

export function Status({ value }: { value: string }) {
  const v = value.toLowerCase()
  const tone = ['healthy', 'applied', 'completed', 'true', 'ready'].includes(v)
    ? 'ok'
    : ['failed', 'error', 'false', 'degraded', 'fenced', 'diverged'].includes(v)
      ? 'bad'
      : 'neutral'
  return <span className={`pill pill-${tone}`}>{value || '–'}</span>
}

export function Alert({ kind = 'error', children }: { kind?: 'error' | 'warn' | 'info' | 'ok'; children: ReactNode }) {
  return (
    <div className={`alert alert-${kind}`} role={kind === 'error' ? 'alert' : 'status'}>
      {children}
    </div>
  )
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty">{children}</div>
}

// ActionButton greys itself out when Kubernetes RBAC says no, and says why.
export function ActionButton({
  access,
  onClick,
  children,
  danger,
  small,
}: {
  access?: AccessResult
  onClick: () => void
  children: ReactNode
  danger?: boolean
  small?: boolean
}) {
  const denied = access !== undefined && !access.allowed
  const title = denied ? `Not allowed: ${access?.reason ?? 'Kubernetes RBAC denies this'}` : undefined
  return (
    <button
      type="button"
      className={`btn btn-secondary ${danger ? 'btn-danger' : ''} ${small ? 'btn-small' : ''}`}
      onClick={onClick}
      disabled={denied}
      title={title}
    >
      {children}
    </button>
  )
}

export function Modal({
  title,
  onClose,
  children,
  wide,
}: {
  title: string
  onClose: () => void
  children: ReactNode
  wide?: boolean
}) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null
    const first = ref.current?.querySelector<HTMLElement>('input, select, textarea, button:not(.modal-close)')
    first?.focus()
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('keydown', onKey)
      prev?.focus()
    }
  }, [onClose])
  return (
    <div className="modal-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className={`modal ${wide ? 'modal-wide' : ''}`} role="dialog" aria-modal="true" aria-label={title} ref={ref}>
        <header className="modal-head">
          <h2>{title}</h2>
          <button type="button" className="modal-close" onClick={onClose} aria-label="Close">
            ×
          </button>
        </header>
        <div className="modal-body">{children}</div>
      </div>
    </div>
  )
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="field">
      <span className="field-label">{label}</span>
      {children}
      {hint && <span className="field-hint">{hint}</span>}
    </label>
  )
}

export function Spinner() {
  return <span className="spinner" aria-label="Loading" />
}
