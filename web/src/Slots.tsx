import { useEffect, useState, type FormEvent } from 'react'
import { api, type Access, type Plan, type SlotsInfo } from './api'
import { Submit, usePlanSubmit } from './Forms'
import { splitList } from './format'
import { useLoad } from './hooks'
import { Alert, Empty, Field, Spinner } from './ui'

// Replication slots (spec.replicationSlots): the standbys' slots, logical
// slot sync so logical replication survives a failover, and copying of
// user-defined slots. The form only plans; the plan dialog asks first.

export function SlotsCard({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const info = useLoad(() => api<SlotsInfo>(`${base}/slots`), `${base}#${bump}`)
  const s = info.data
  const [ha, setHa] = useState(true)
  const [logical, setLogical] = useState(false)
  const [replicas, setReplicas] = useState(false)
  const [exclude, setExclude] = useState('')
  const [interval, setInterval] = useState('30')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  useEffect(() => {
    if (!s) return
    setHa(s.highAvailability)
    setLogical(s.synchronizeLogicalDecoding)
    setReplicas(s.synchronizeReplicas)
    setExclude((s.excludePatterns ?? []).join(', '))
    setInterval(String(s.updateInterval))
  }, [s])
  if (!s) {
    return info.error ? (
      <Alert>{info.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading replication slots…
      </Empty>
    )
  }
  const denied = access?.editCluster && !access.editCluster.allowed ? access.editCluster : undefined
  const send = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = {}
    if (ha !== s.highAvailability) body.highAvailability = ha
    if (logical !== s.synchronizeLogicalDecoding) body.synchronizeLogicalDecoding = logical
    if (replicas !== s.synchronizeReplicas) body.synchronizeReplicas = replicas
    const pats = splitList(exclude)
    if (pats.join(',') !== (s.excludePatterns ?? []).join(',')) body.excludePatterns = pats
    if (Number(interval) !== s.updateInterval) body.updateInterval = Number(interval)
    submit(`${base}/slots/plan`, body)
  }
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Replication slots</h2>
          <p className="muted">
            <code>spec.replicationSlots</code>
            {s.major ? ` · PostgreSQL ${s.major}` : ''}. Changes take effect by reload; nothing restarts.
          </p>
        </div>
      </div>
      <p>
        <strong>Now:</strong> {s.summary}.
      </p>
      {(s.warnings ?? []).map((w) => (
        <Alert key={w} kind="warn">
          {w}
        </Alert>
      ))}
      {denied && <Alert kind="warn">You cannot change this cluster: {denied.reason ?? 'Kubernetes RBAC denies patching it'}.</Alert>}
      <form className="form" onSubmit={send}>
        <label className="check">
          <input type="checkbox" checked={ha} onChange={(e) => setHa(e.target.checked)} /> Keep a slot for each standby (prefix <code>{s.slotPrefix}</code>), so
          the primary keeps the WAL they still need
        </label>
        <label className="check">
          <input type="checkbox" checked={logical} onChange={(e) => setLogical(e.target.checked)} disabled={!ha} /> Copy logical replication slots to the
          standbys, so subscribers carry on after a failover or switchover
          {s.major && s.major >= 17 ? ' (also sets hot_standby_feedback = on)' : ' (PostgreSQL 17, or pg_failover_slots)'}
        </label>
        <label className="check">
          <input type="checkbox" checked={replicas} onChange={(e) => setReplicas(e.target.checked)} /> Copy user-defined physical slots to the standbys
        </label>
        <div className="grid-2">
          {replicas && (
            <Field label="Except slots matching" hint="Comma-separated regular expressions, such as ^tmp_.">
              <input className="mono" value={exclude} onChange={(e) => setExclude(e.target.value)} spellCheck={false} />
            </Field>
          )}
          <Field label="Status update interval (seconds)">
            <input type="number" min={1} value={interval} onChange={(e) => setInterval(e.target.value)} />
          </Field>
        </div>
        <Submit busy={busy} error={error} />
      </form>
    </section>
  )
}
