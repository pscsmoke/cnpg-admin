import { useEffect, useState } from 'react'
import { api, type Access, type Plan, type TuningAdvice } from './api'
import { usePlanSubmit } from './Forms'
import { useLoad } from './hooks'
import { Alert, Empty, Field, Spinner } from './ui'

// Tuning advice: suggested PostgreSQL parameters from the instance's CPU,
// memory, volumes and a chosen workload, PGTune style. Applying plans the
// ticked suggestions through the normal config change.

const WORKLOADS: [string, string][] = [
  ['oltp', 'OLTP: many short transactions'],
  ['web', 'Web application: many connections, simple queries'],
  ['mixed', 'Mixed: transactions and reports'],
  ['olap', 'Analytics: few, large queries'],
]

export function TuningCard({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const [workload, setWorkload] = useState('oltp')
  const advice = useLoad(() => api<TuningAdvice>(`${base}/tuning?workload=${workload}`), `${base}#${workload}#${bump}`)
  const a = advice.data
  const [picked, setPicked] = useState<Record<string, boolean>>({})
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  useEffect(() => {
    setPicked(Object.fromEntries((a?.suggestions ?? []).map((s) => [s.name, true])))
  }, [a])
  const denied = access?.editCluster && !access.editCluster.allowed ? access.editCluster : undefined
  const chosen = (a?.suggestions ?? []).filter((s) => picked[s.name])
  const apply = () => submit(`${base}/config/plan`, { set: Object.fromEntries(chosen.map((s) => [s.name, s.suggested])) })

  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Tuning advice</h2>
          <p className="muted">
            Suggested parameters for the instance's resources and your workload, using common sizing rules. They do not look at your queries.
          </p>
        </div>
      </div>
      <Field label="Workload">
        <select value={workload} onChange={(e) => setWorkload(e.target.value)}>
          {WORKLOADS.map(([v, l]) => (
            <option key={v} value={v}>
              {l}
            </option>
          ))}
        </select>
      </Field>
      {advice.error && <Alert kind="warn">{advice.error}</Alert>}
      {!a && !advice.error && (
        <Empty>
          <Spinner /> Working out suggestions…
        </Empty>
      )}
      {a && (
        <>
          <p className="muted">
            Sized for {a.memory} memory{a.cpu ? `, ${a.cpu} CPU` : ''}, max_connections {a.maxConnections}
            {a.walVolume ? `, WAL on ${a.walVolume}` : ''}.
          </p>
          {a.suggestions.length === 0 ? (
            <p>Every parameter is within the suggested range.</p>
          ) : (
            <table className="table compact">
              <thead>
                <tr>
                  <th />
                  <th>Parameter</th>
                  <th>Now</th>
                  <th>Suggested</th>
                  <th>Applies by</th>
                  <th>Why</th>
                </tr>
              </thead>
              <tbody>
                {a.suggestions.map((s) => (
                  <tr key={s.name}>
                    <td>
                      <input
                        type="checkbox"
                        aria-label={`Apply ${s.name}`}
                        checked={!!picked[s.name]}
                        onChange={(e) => setPicked({ ...picked, [s.name]: e.target.checked })}
                      />
                    </td>
                    <td className="mono">{s.name}</td>
                    <td className="mono">
                      {s.current}
                      {s.default ? <span className="muted"> (default)</span> : null}
                    </td>
                    <td className="mono">{s.suggested}</td>
                    <td>{s.restart ? 'restart' : 'reload'}</td>
                    <td className="muted">{s.reason}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {(a.fine ?? []).length > 0 && <p className="muted">Already fine: {a.fine!.join(', ')}.</p>}
          {(a.notes ?? []).map((n) => (
            <p key={n} className="muted">
              {n}
            </p>
          ))}
          {denied && <Alert kind="warn">You cannot change this cluster: {denied.reason ?? 'Kubernetes RBAC denies patching it'}.</Alert>}
          {error && <Alert>{error}</Alert>}
          {a.suggestions.length > 0 && (
            <div className="actions">
              <span className="muted">The plan shows a diff and what restarts before anything changes.</span>
              <button type="button" className="btn btn-primary" disabled={busy || chosen.length === 0 || !!denied} onClick={apply}>
                {busy ? 'Checking…' : `Plan ${chosen.length} change${chosen.length === 1 ? '' : 's'}`}
              </button>
            </div>
          )}
        </>
      )}
    </section>
  )
}
