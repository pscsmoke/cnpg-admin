import { Fragment, useState } from 'react'
import { actorText, api, type AuditEvent, type AuditLog, type AuditRecord, type AuditVerify, type Session } from './api'
import { when } from './format'
import { useLoad } from './hooks'
import { href } from './router'
import { Alert, Empty, Field, Spinner, Status } from './ui'

const SINCE: [string, string][] = [
  ['', 'any time'],
  ['1h', 'last hour'],
  ['24h', 'last 24 hours'],
  ['168h', 'last 7 days'],
  ['720h', 'last 30 days'],
]

const GROUPS = ['', 'cluster', 'database', 'role', 'backup', 'schedule', 'replica', 'credentials']

export interface AuditQuery {
  since?: string
  action?: string
  context?: string
  namespace?: string
  cluster?: string
  actor?: string
  result?: string
  via?: string
  limit?: number
}

export function auditPath(q: AuditQuery): string {
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(q)) if (v) p.set(k, String(v))
  const s = p.toString()
  return `/api/audit${s ? '?' + s : ''}`
}

// AuditTable lists admin audit records; a row opens its details.
export function AuditTable({ records, showCluster = true }: { records: AuditRecord[]; showCluster?: boolean }) {
  const [open, setOpen] = useState<string>()
  const cols = showCluster ? 7 : 6
  return (
    <table className="table compact">
      <thead>
        <tr>
          <th>Time</th>
          <th>Who</th>
          <th>Via</th>
          {showCluster && <th>Cluster</th>}
          <th>Action</th>
          <th>Result</th>
          <th>What</th>
        </tr>
      </thead>
      <tbody>
        {records.map((r) => (
          <Fragment key={r.id}>
            <tr className={r.result === 'failed' ? 'row-failed' : ''} onClick={() => setOpen(open === r.id ? undefined : r.id)} style={{ cursor: 'pointer' }}>
              <td title={r.time}>{when(r.time)}</td>
              <td title={[r.actor.osUser && `${r.actor.osUser}@${r.actor.host}`, r.actor.remote].filter(Boolean).join(' · ')}>{actorText(r.actor)}</td>
              <td>{r.interface}</td>
              {showCluster && (
                <td>
                  {r.cluster ? (
                    <a href={href({ page: 'cluster', context: r.context, namespace: r.namespace ?? '', name: r.cluster, tab: 'audit' })} onClick={(e) => e.stopPropagation()}>
                      {r.namespace}/{r.cluster}
                    </a>
                  ) : (
                    '–'
                  )}
                  <div className="sub">{r.context}</div>
                </td>
              )}
              <td className="mono">{r.action}</td>
              <td>
                <Status value={r.result} />
              </td>
              <td className="wrap">
                {r.title}
                {r.error && <div className="sub error-text">{r.error}</div>}
              </td>
            </tr>
            {open === r.id && (
              <tr className="audit-detail">
                <td colSpan={cols}>
                  <dl className="kv">
                    <dt>Kubernetes user</dt>
                    <dd>{r.actor.kubeUser || <span className="muted">not reported</span>}</dd>
                    <dt>Local account</dt>
                    <dd>{r.actor.osUser ? `${r.actor.osUser}@${r.actor.host}` : '–'}</dd>
                    {r.actor.remote && (
                      <>
                        <dt>Browser</dt>
                        <dd className="mono">{r.actor.remote}</dd>
                      </>
                    )}
                    <dt>Context</dt>
                    <dd>{r.context || '–'}</dd>
                    {(r.details ?? []).map((d, i) => (
                      <Fragment key={i}>
                        <dt>{d.label}</dt>
                        <dd>{d.value}</dd>
                      </Fragment>
                    ))}
                    {(r.steps ?? []).length > 0 && (
                      <>
                        <dt>API calls</dt>
                        <dd className="mono">
                          {r.steps!.map((s, i) => (
                            <div key={i}>
                              {s.verb} {s.kind} {s.namespace}/{s.name}
                            </div>
                          ))}
                        </dd>
                      </>
                    )}
                    <dt>Took</dt>
                    <dd>{r.durationMs} ms</dd>
                    <dt>Kubernetes Event</dt>
                    <dd>{r.event || '–'}</dd>
                    <dt>Record</dt>
                    <dd className="mono">{r.id}</dd>
                  </dl>
                </td>
              </tr>
            )}
          </Fragment>
        ))}
      </tbody>
    </table>
  )
}

export function AuditPage({ session }: { session: Session }) {
  const [q, setQ] = useState<AuditQuery>({ since: '168h' })
  const path = auditPath(q)
  const log = useLoad(() => api<AuditLog>(path), path, 15000)
  const [verify, setVerify] = useState<{ busy?: boolean; data?: AuditVerify; error?: string }>({})
  const [evCtx, setEvCtx] = useState(session.contexts[0] ?? '')
  const events = useLoad(
    () => (evCtx ? api<AuditEvent[]>(`/api/contexts/${encodeURIComponent(evCtx)}/audit-events`) : Promise.resolve([])),
    `events:${evCtx}`,
  )
  const set = (k: keyof AuditQuery) => (v: string) => setQ((o) => ({ ...o, [k]: v }))

  const check = async () => {
    setVerify({ busy: true })
    try {
      setVerify({ data: await api<AuditVerify>('/api/audit/verify') })
    } catch (e) {
      setVerify({ error: String(e instanceof Error ? e.message : e) })
    }
  }

  return (
    <main className="page">
      <div className="page-head">
        <div>
          <h1>Audit</h1>
          <p className="muted">
            Every change and password reveal made with cnpg-admin, from the CLI, the TUI and this dashboard, on this machine.
            {session.auditLog ? (
              <>
                {' '}
                Log: <code>{session.auditLog}</code>
              </>
            ) : (
              ' The audit log is off (--audit-log off).'
            )}
          </p>
        </div>
        <div className="toolbar">
          <button type="button" className="btn btn-secondary" onClick={check} disabled={verify.busy || !session.auditLog}>
            {verify.busy ? <Spinner /> : 'Verify chain'}
          </button>
          <button type="button" className="btn btn-secondary" onClick={log.reload} disabled={log.loading}>
            {log.loading ? <Spinner /> : 'Refresh'}
          </button>
        </div>
      </div>
      {verify.error && <Alert>{verify.error}</Alert>}
      {verify.data &&
        (verify.data.report.problems.length === 0 ? (
          <Alert kind="ok">
            <span className="chain-ok">Chain intact</span> · {verify.data.report.records} record(s). Last hash{' '}
            <code>{verify.data.lastHash.slice(0, 16) || '–'}…</code>; keep it elsewhere to detect lines cut from the end.
          </Alert>
        ) : (
          <Alert>
            <span className="chain-bad">Chain broken.</span> {verify.data.report.problems.join(' · ')}
          </Alert>
        ))}

      <section className="card">
        <div className="filters">
          <Field label="When">
            <select value={q.since ?? ''} onChange={(e) => set('since')(e.target.value)}>
              {SINCE.map(([v, l]) => (
                <option key={v} value={v}>
                  {l}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Action">
            <select value={q.action ?? ''} onChange={(e) => set('action')(e.target.value)}>
              {GROUPS.map((g) => (
                <option key={g} value={g}>
                  {g || 'any'}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Result">
            <select value={q.result ?? ''} onChange={(e) => set('result')(e.target.value)}>
              {['', 'applied', 'failed', 'revealed'].map((g) => (
                <option key={g} value={g}>
                  {g || 'any'}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Via">
            <select value={q.via ?? ''} onChange={(e) => set('via')(e.target.value)}>
              {['', 'cli', 'tui', 'web'].map((g) => (
                <option key={g} value={g}>
                  {g || 'any'}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Context">
            <select value={q.context ?? ''} onChange={(e) => set('context')(e.target.value)}>
              <option value="">any</option>
              {session.contexts.map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Cluster">
            <input value={q.cluster ?? ''} onChange={(e) => set('cluster')(e.target.value)} placeholder="name" />
          </Field>
          <Field label="Who">
            <input value={q.actor ?? ''} onChange={(e) => set('actor')(e.target.value)} placeholder="user name" />
          </Field>
        </div>
        {log.error && <Alert>{log.error}</Alert>}
        {!log.data ? (
          !log.error && (
            <Empty>
              <Spinner /> Reading the audit log…
            </Empty>
          )
        ) : log.data.records.length === 0 ? (
          <Empty>No matching records.</Empty>
        ) : (
          <>
            <AuditTable records={log.data.records} />
            <p className="sub">{log.data.records.length} record(s), newest first. Click a row for details.</p>
          </>
        )}
      </section>

      <section className="card">
        <div className="card-head">
          <div>
            <h2>Kubernetes Events from every admin</h2>
            <p className="muted">
              cnpg-admin also writes each change as an Event on the PostgreSQL cluster, so changes made from other machines show
              here. The API server keeps Events for about an hour by default.
            </p>
          </div>
          <Field label="Context">
            <select value={evCtx} onChange={(e) => setEvCtx(e.target.value)}>
              {session.contexts.map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
            </select>
          </Field>
        </div>
        {events.error && <Alert>{events.error}</Alert>}
        {!events.data ? (
          !events.error && (
            <Empty>
              <Spinner /> Reading Events…
            </Empty>
          )
        ) : events.data.length === 0 ? (
          <Empty>No cnpg-admin Events in {evCtx} right now.</Empty>
        ) : (
          <table className="table compact">
            <thead>
              <tr>
                <th>Time</th>
                <th>Cluster</th>
                <th>Who</th>
                <th>Action</th>
                <th>Result</th>
                <th>Note</th>
              </tr>
            </thead>
            <tbody>
              {events.data.map((e, i) => (
                <tr key={e.id || i}>
                  <td>{when(e.time)}</td>
                  <td>
                    {e.namespace}/{e.cluster}
                  </td>
                  <td>{e.actor || '–'}</td>
                  <td className="mono">{e.action}</td>
                  <td>
                    <Status value={e.result} />
                  </td>
                  <td className="wrap">{e.note}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </main>
  )
}
