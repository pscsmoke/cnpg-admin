import { useState } from 'react'
import { api, type Access, type SessionReport, type StatementReport } from './api'
import { useLoad } from './hooks'
import { Alert, Empty, Spinner } from './ui'

// Query insights, read-only: sessions, lock waits and long transactions
// from pg_stat_activity, and the heaviest statements from
// pg_stat_statements. Both are fixed SELECTs run with psql in an instance
// pod (pods/exec), like the Inspect tab.

function dur(s?: number): string {
  if (s === undefined || s === null) return '–'
  if (s < 1) return `${Math.round(s * 1000)}ms`
  if (s < 60) return `${s.toFixed(1)}s`
  if (s < 3600) return `${Math.floor(s / 60)}m ${Math.round(s % 60)}s`
  if (s < 86400) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
  return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`
}

function ms(v: number): string {
  return dur(v / 1000)
}

export function SessionsCard({ base, access }: { base: string; access?: Access }) {
  const [all, setAll] = useState(false)
  const [idle, setIdle] = useState(false)
  const [min, setMin] = useState('1')
  const denied = access?.inspect && !access.inspect.allowed
  const q = `all=${all}&idle=${idle}&min=${encodeURIComponent(min || '0')}`
  const rep = useLoad(() => (denied ? Promise.resolve(undefined) : api<SessionReport>(`${base}/sessions?${q}`)), `${base}#sessions#${q}#${denied}`, 15_000)
  const r = rep.data
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Sessions and locks</h2>
          <p className="muted">
            <code>pg_stat_activity</code>, refreshed every 15 seconds. Sessions that block others come first. Read-only: cancel or terminate a session with
            psql (<code>pg_cancel_backend</code>).
          </p>
        </div>
        <div className="toolbar">
          <label className="check">
            <input type="checkbox" checked={all} onChange={(e) => setAll(e.target.checked)} /> All instances
          </label>
          <label className="check">
            <input type="checkbox" checked={idle} onChange={(e) => setIdle(e.target.checked)} /> Idle
          </label>
          <label className="check">
            Longer than <input className="mono" style={{ width: '4em' }} type="number" min={0} value={min} onChange={(e) => setMin(e.target.value)} /> s
          </label>
          <button type="button" className="btn btn-secondary" onClick={rep.reload} disabled={rep.loading || denied}>
            {rep.loading ? <Spinner /> : 'Refresh'}
          </button>
        </div>
      </div>
      {denied && <Alert kind="warn">Kubernetes RBAC does not let you exec into this cluster's pods ({access?.inspect?.reason}).</Alert>}
      {rep.error && <Alert>{rep.error}</Alert>}
      {!r && !rep.error && !denied && (
        <Empty>
          <Spinner /> Reading sessions…
        </Empty>
      )}
      {r && (
        <>
          <p>
            <strong>{r.total}</strong> client sessions on {r.instances.join(', ')} · <strong>{r.blocked}</strong> waiting on a lock · longest transaction{' '}
            <strong>{dur(r.longestXactSeconds)}</strong>
          </p>
          {(r.blockers ?? []).map((b) => (
            <Alert key={b} kind="warn">
              Blocking: {b}
            </Alert>
          ))}
          {(r.warnings ?? []).map((w) => (
            <Alert key={w} kind="warn">
              {w}
            </Alert>
          ))}
          {r.sessions.length === 0 ? (
            <p className="muted">No sessions match.</p>
          ) : (
            <table className="table compact">
              <thead>
                <tr>
                  <th>Instance</th>
                  <th>PID</th>
                  <th>User</th>
                  <th>Database</th>
                  <th>State</th>
                  <th>Wait</th>
                  <th>Transaction</th>
                  <th>Query</th>
                  <th>Blocked by</th>
                  <th>Blocks</th>
                  <th>Statement</th>
                </tr>
              </thead>
              <tbody>
                {r.sessions.map((s) => (
                  <tr key={`${s.instance}/${s.pid}`}>
                    <td className="mono">{s.instance}</td>
                    <td className="mono">{s.pid}</td>
                    <td>{s.user || '–'}</td>
                    <td>{s.database || '–'}</td>
                    <td>{s.state}</td>
                    <td>{s.waitType ? `${s.waitType}: ${s.wait}` : '–'}</td>
                    <td>{dur(s.xactSeconds)}</td>
                    <td>{dur(s.querySeconds)}</td>
                    <td className="mono">{s.blockedBy?.length ? s.blockedBy.join(', ') : '–'}</td>
                    <td>{s.blocking ? <span className="badge backup-warning">{s.blocking}</span> : '–'}</td>
                    <td className="mono" title={s.query} style={{ maxWidth: '28rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {s.query}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </>
      )}
    </section>
  )
}

export function TopStatementsCard({ base, access }: { base: string; access?: Access }) {
  const [order, setOrder] = useState('total')
  const denied = access?.inspect && !access.inspect.allowed
  const rep = useLoad(() => (denied ? Promise.resolve(undefined) : api<StatementReport>(`${base}/statements?order=${order}&limit=25`)), `${base}#statements#${order}#${denied}`)
  const r = rep.data
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Top statements</h2>
          <p className="muted">
            <code>pg_stat_statements</code> on {r?.instance ?? 'the primary'}, since its statistics were last reset. Statements are normalized: constants
            show as <code>$1</code>.
          </p>
        </div>
        <div className="toolbar">
          <label className="check">
            Order by{' '}
            <select value={order} onChange={(e) => setOrder(e.target.value)}>
              <option value="total">total time</option>
              <option value="mean">mean time</option>
              <option value="calls">calls</option>
              <option value="io">reads and temp files</option>
              <option value="rows">rows</option>
            </select>
          </label>
          <button type="button" className="btn btn-secondary" onClick={rep.reload} disabled={rep.loading || denied}>
            {rep.loading ? <Spinner /> : 'Refresh'}
          </button>
        </div>
      </div>
      {rep.error && <Alert>{rep.error}</Alert>}
      {!r && !rep.error && !denied && (
        <Empty>
          <Spinner /> Reading statements…
        </Empty>
      )}
      {r && !r.available && <Alert kind="warn">{(r.hint ?? '').replace('CLUSTER', r.cluster)}</Alert>}
      {r && r.available && r.statements.length === 0 && <p className="muted">No statements recorded yet.</p>}
      {r && r.available && r.statements.length > 0 && (
        <table className="table compact">
          <thead>
            <tr>
              <th>Share</th>
              <th>Calls</th>
              <th>Total</th>
              <th>Mean</th>
              <th>Rows</th>
              <th>Blocks read</th>
              <th>User</th>
              <th>Database</th>
              <th>Statement</th>
            </tr>
          </thead>
          <tbody>
            {r.statements.map((s) => (
              <tr key={s.queryId + s.user + s.database}>
                <td>{s.sharePct.toFixed(1)}%</td>
                <td>{s.calls.toLocaleString()}</td>
                <td>{ms(s.totalMs)}</td>
                <td>{ms(s.meanMs)}</td>
                <td>{s.rows.toLocaleString()}</td>
                <td>{s.blocksRead.toLocaleString()}</td>
                <td>{s.user || '–'}</td>
                <td>{s.database || '–'}</td>
                <td className="mono" title={s.query} style={{ maxWidth: '32rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  {s.query}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}
