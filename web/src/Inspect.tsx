import { useState, type FormEvent, type KeyboardEvent } from 'react'
import {
  ApiError,
  api,
  errorText,
  formatMetric,
  type Access,
  type ClusterDetail,
  type ConsoleResult,
  type DatabaseDetail,
  type Drift,
  type InspectReport,
  type LiveDatabase,
  type Plan,
} from './api'
import { duration } from './format'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Modal, Spinner } from './ui'

// Read-only inspection and the query console. Both read PostgreSQL
// directly; nothing here changes it. Inspection runs fixed SELECTs with psql
// over pods/exec; the console runs one statement as a read-only role over
// pods/portforward. Every console statement is in the audit log.

const bytes = (n: number | null | undefined) => (n === null || n === undefined ? '–' : formatMetric('bytes', n))

function ManagedBadge({ db }: { db: LiveDatabase }) {
  switch (db.managedBy) {
    case 'Database':
      return <span className="mono">{db.resource}</span>
    case 'bootstrap':
      return <span className="muted">bootstrap</span>
    case 'system':
      return <span className="muted">system</span>
  }
  return <span className="pill pill-neutral" title="No Database resource declares this database">unmanaged</span>
}

function driftText(d: Drift): string {
  const what = d.database ? `${d.kind} ${d.name} in ${d.database}` : `${d.kind} ${d.name}`
  if (d.problem === 'missing') return `${what} is declared but does not exist`
  if (d.problem === 'unexpected') return `${what} is declared absent but exists`
  return `${what}: ${d.field} is ${d.actual || '–'}, declared ${d.declared || '–'}`
}

function DriftList({ drift }: { drift: Drift[] }) {
  return (
    <table className="table">
      <thead>
        <tr>
          <th>Difference</th>
          <th>Declared by</th>
          <th>Note</th>
        </tr>
      </thead>
      <tbody>
        {drift.map((d, i) => (
          <tr key={i}>
            <td>
              <span className={`pill ${d.problem === 'mismatch' ? 'pill-neutral' : 'pill-bad'}`}>{d.problem}</span> {driftText(d)}
            </td>
            <td className="mono">{d.resource}</td>
            <td className="sub">{d.note || '–'}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

export function InspectCard({ base, access }: { base: string; access?: Access }) {
  const [unmanagedOnly, setUnmanagedOnly] = useState(false)
  const [open, setOpen] = useState<string>()
  const denied = access?.inspect && !access.inspect.allowed
  const rep = useLoad(() => (denied ? Promise.resolve(undefined) : api<InspectReport>(`${base}/inspect`)), `${base}#inspect#${denied}`)
  const r = rep.data
  const dbs = r ? (unmanagedOnly ? r.databases.filter((d) => d.exists && d.managedBy === '') : r.databases) : []
  const unmanaged = r ? r.databases.filter((d) => d.exists && d.managedBy === '').length : 0
  const dbDrift = r ? r.drift.filter((d) => d.kind !== 'role') : []
  const roleDrift = r ? r.drift.filter((d) => d.kind === 'role') : []
  return (
    <>
      <section className="card">
        <div className="card-head">
          <p className="muted">
            Every database in PostgreSQL, read directly and read-only: fixed <code>SELECT</code> queries run with psql inside an
            instance pod, in a read-only session. Connections are counted on every instance. Needs <code>create</code> on{' '}
            <code>pods/exec</code>.
          </p>
          <div className="toolbar">
            <label className="check">
              <input type="checkbox" checked={unmanagedOnly} onChange={(e) => setUnmanagedOnly(e.target.checked)} /> Unmanaged only
            </label>
            <button type="button" className="btn btn-secondary" onClick={rep.reload} disabled={rep.loading || denied}>
              {rep.loading ? <Spinner /> : 'Refresh'}
            </button>
          </div>
        </div>
        {denied && <Alert kind="warn">Kubernetes RBAC does not let you exec into this cluster's pods ({access?.inspect?.reason}).</Alert>}
        {rep.error && <Alert>{rep.error}</Alert>}
        {r?.warnings?.map((w) => (
          <Alert key={w} kind="warn">
            {w}
          </Alert>
        ))}
        {!r ? (
          !rep.error && !denied && (
            <Empty>
              <Spinner /> Reading PostgreSQL…
            </Empty>
          )
        ) : (
          <>
            <p className="muted">
              PostgreSQL {r.version}, read from <strong>{r.instance}</strong> ({r.primary ? 'primary' : 'replica'}) · connections by
              instance:{' '}
              {r.instances.map((i) => (i.error ? `${i.pod} unreadable` : `${i.pod} ${i.connections}`)).join(', ')} of{' '}
              {r.maxConnections} each
              {unmanaged > 0 && (
                <>
                  {' '}
                  · <strong>{unmanaged}</strong> unmanaged
                </>
              )}
            </p>
            {dbs.length === 0 ? (
              <Empty>No databases to show.</Empty>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>Database</th>
                    <th>Owner</th>
                    <th className="right">Size</th>
                    <th className="right">Connections</th>
                    <th className="right">XID age</th>
                    <th>Managed by</th>
                    <th>Drift</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {dbs.map((d) => (
                    <tr key={d.name}>
                      <td>
                        <strong>{d.name}</strong>
                        {!d.exists && <div className="sub">missing in PostgreSQL</div>}
                      </td>
                      <td>{d.owner}</td>
                      <td className="right">{d.exists ? bytes(d.sizeBytes) : '–'}</td>
                      <td className="right" title={d.connections.byInstance ? Object.entries(d.connections.byInstance).map(([k, v]) => `${k}: ${v}`).join('\n') : ''}>
                        {d.exists ? (
                          <>
                            {d.connections.total}
                            {d.connections.active > 0 && <span className="sub"> ({d.connections.active} active)</span>}
                          </>
                        ) : (
                          '–'
                        )}
                      </td>
                      <td className="right">{d.exists ? d.xidAge.toLocaleString() : '–'}</td>
                      <td>
                        <ManagedBadge db={d} />
                      </td>
                      <td>{d.drift > 0 ? <span className="pill pill-bad">{d.drift}</span> : <span className="muted">–</span>}</td>
                      <td className="right">
                        <button type="button" className="btn btn-secondary btn-small" onClick={() => setOpen(d.name)}>
                          Details
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </>
        )}
      </section>
      {r && (
        <section className="card">
          <h2>Drift</h2>
          <p className="muted">
            Where PostgreSQL differs from the <code>Database</code>, <code>DatabaseRole</code> and Cluster{' '}
            <code>spec.managed.roles</code> resources. Only fields a resource sets are compared.
          </p>
          {r.drift.length === 0 ? (
            <Alert kind="ok">No drift: PostgreSQL matches the resources.</Alert>
          ) : (
            <>
              {dbDrift.length > 0 && <DriftList drift={dbDrift} />}
              {roleDrift.length > 0 && (
                <>
                  <h3>Roles</h3>
                  <DriftList drift={roleDrift} />
                </>
              )}
            </>
          )}
        </section>
      )}
      {open && <DetailDialog base={base} name={open} onClose={() => setOpen(undefined)} />}
    </>
  )
}

function DetailDialog({ base, name, onClose }: { base: string; name: string; onClose: () => void }) {
  const path = `${base}/inspect/databases/${encodeURIComponent(name)}`
  const d = useLoad(() => api<DatabaseDetail>(path), path)
  const x = d.data
  const db = x?.database
  const hit = x?.stats && x.stats.blocksHit + x.stats.blocksRead > 0 ? (100 * x.stats.blocksHit) / (x.stats.blocksHit + x.stats.blocksRead) : undefined
  return (
    <Modal title={`Database ${name}`} onClose={onClose} wide>
      {d.error && <Alert>{d.error}</Alert>}
      {!x ? (
        !d.error && (
          <Empty>
            <Spinner /> Reading {name}…
          </Empty>
        )
      ) : (
        <>
          {x.warnings?.map((w) => (
            <Alert key={w} kind="warn">
              {w}
            </Alert>
          ))}
          <dl className="kv">
            <dt>Managed by</dt>
            <dd>{db && <ManagedBadge db={db} />}{db?.resourceStatus && <span className="sub"> ({db.resourceStatus})</span>}</dd>
            {db?.exists ? (
              <>
                <dt>Owner</dt>
                <dd>{db.owner}</dd>
                <dt>Size</dt>
                <dd>{bytes(db.sizeBytes)}</dd>
                <dt>Encoding / locale</dt>
                <dd>
                  {db.encoding} · {db.localeProvider && db.localeProvider !== 'libc' ? `${db.localeProvider} ${db.locale ?? ''}` : db.collate}
                </dd>
                <dt>Connections</dt>
                <dd>
                  {db.connections.total} ({db.connections.active} active, {db.connections.idle} idle, {db.connections.idleInTransaction} idle in
                  transaction, {db.connections.waitingOnLock} waiting on a lock) · limit {db.connectionLimit < 0 ? 'none' : db.connectionLimit}
                </dd>
                {db.connections.oldestXactSeconds > 0 && (
                  <>
                    <dt>Oldest transaction</dt>
                    <dd>{duration(db.connections.oldestXactSeconds * 1000)}</dd>
                  </>
                )}
                <dt>XID age</dt>
                <dd>{db.xidAge.toLocaleString()}</dd>
                {x.stats && (
                  <>
                    <dt>Cache hits</dt>
                    <dd>{hit === undefined ? '–' : `${hit.toFixed(1)}%`}</dd>
                    <dt>Transactions</dt>
                    <dd>
                      {x.stats.commits.toLocaleString()} committed, {x.stats.rollbacks.toLocaleString()} rolled back, {x.stats.deadlocks} deadlocks
                    </dd>
                  </>
                )}
                <dt>Extensions</dt>
                <dd>{x.extensions.map((e) => `${e.name} ${e.version}`).join(', ') || '–'}</dd>
                <dt>Schemas</dt>
                <dd>{x.schemas.map((s) => `${s.name} (${s.owner})`).join(', ') || '–'}</dd>
              </>
            ) : (
              <>
                <dt>State</dt>
                <dd>Declared but missing in PostgreSQL</dd>
              </>
            )}
          </dl>
          {x.sessions.length > 0 && (
            <>
              <h3>Who is connected</h3>
              <table className="table">
                <thead>
                  <tr>
                    <th>Instance</th>
                    <th>User</th>
                    <th>Application</th>
                    <th>State</th>
                    <th className="right">Count</th>
                    <th className="right">Oldest xact</th>
                  </tr>
                </thead>
                <tbody>
                  {x.sessions.map((s, i) => (
                    <tr key={i}>
                      <td className="mono">{s.instance}</td>
                      <td>{s.user || '–'}</td>
                      <td>{s.application || '–'}</td>
                      <td>
                        {s.state || '–'}
                        {s.waitingOnLock > 0 && <span className="sub"> ({s.waitingOnLock} waiting on a lock)</span>}
                      </td>
                      <td className="right">{s.count}</td>
                      <td className="right">{s.oldestXactSeconds > 0 ? duration(s.oldestXactSeconds * 1000) : '–'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}
          {x.tables.length > 0 && (
            <>
              <h3>Largest tables</h3>
              <table className="table">
                <thead>
                  <tr>
                    <th>Table</th>
                    <th className="right">Total</th>
                    <th className="right">Data</th>
                    <th className="right">Rows (est.)</th>
                  </tr>
                </thead>
                <tbody>
                  {x.tables.map((t) => (
                    <tr key={`${t.schema}.${t.name}`}>
                      <td className="mono">
                        {t.schema}.{t.name}
                      </td>
                      <td className="right">{bytes(t.totalBytes)}</td>
                      <td className="right">{bytes(t.tableBytes)}</td>
                      <td className="right">{t.estimatedRows.toLocaleString()}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </>
          )}
          {x.drift.length > 0 && (
            <>
              <h3>Drift</h3>
              <DriftList drift={x.drift} />
            </>
          )}
        </>
      )}
    </Modal>
  )
}

export function ConsoleCard({
  base,
  cluster,
  access,
  onPlanned,
}: {
  base: string
  cluster: ClusterDetail
  access?: Access
  onPlanned: (p: Plan) => void
}) {
  const [database, setDatabase] = useState('app')
  const [instance, setInstance] = useState('')
  const [sql, setSQL] = useState('SELECT now()')
  const [maxRows, setMaxRows] = useState(200)
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<ConsoleResult>()
  const [error, setError] = useState<string>()
  const [notSetUp, setNotSetUp] = useState(false)
  const [setupError, setSetupError] = useState<string>()
  const denied = access?.console && !access.console.allowed
  const secretDenied = access?.consoleSecret && !access.consoleSecret.allowed

  const run = async (e?: FormEvent) => {
    e?.preventDefault()
    setBusy(true)
    setError(undefined)
    try {
      const r = await api<ConsoleResult>(`${base}/console/query`, { method: 'POST', body: { database, sql, instance: instance || undefined, maxRows } })
      setResult(r)
      setNotSetUp(false)
    } catch (err) {
      setResult(undefined)
      if (err instanceof ApiError && err.code === 'notSetUp') setNotSetUp(true)
      else setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }
  const setup = async () => {
    setSetupError(undefined)
    try {
      onPlanned(await api<Plan>(`${base}/console/setup/plan`, { method: 'POST', body: {} }))
    } catch (err) {
      setSetupError(errorText(err))
    }
  }
  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) void run()
  }
  return (
    <section className="card">
      <div className="card-head">
        <p className="muted">
          Run one read-only statement. It logs in as <code>cnpgadmin_readonly</code> (member of <code>pg_read_all_data</code> and{' '}
          <code>pg_read_all_stats</code>, nothing else), in a read-only transaction that is rolled back, on a replica when there is one.
          Every statement is written to the audit log.
        </p>
      </div>
      {denied && <Alert kind="warn">Kubernetes RBAC does not let you port-forward to this cluster's pods ({access?.console?.reason}).</Alert>}
      {!denied && secretDenied && !notSetUp && (
        <Alert kind="warn">You cannot read the console role's Secret ({access?.consoleSecret?.reason}); queries will be refused.</Alert>
      )}
      {notSetUp && (
        <Alert kind="info">
          The console is not set up on this cluster yet. Setting it up adds the read-only role to the Cluster's{' '}
          <code>spec.managed.roles</code> with a generated password in a Secret; the operator creates the role.{' '}
          <ActionButton small access={access?.consoleSetup} onClick={setup}>
            Set up console…
          </ActionButton>
          {setupError && <div className="sub">{setupError}</div>}
        </Alert>
      )}
      <form onSubmit={run} className="form">
        <div className="row">
          <Field label="Database">
            <input value={database} onChange={(e) => setDatabase(e.target.value)} required spellCheck={false} />
          </Field>
          <Field label="Instance">
            <select value={instance} onChange={(e) => setInstance(e.target.value)}>
              <option value="">A replica, else the primary</option>
              {cluster.instanceList.map((i) => (
                <option key={i.name} value={i.name}>
                  {i.name}
                  {i.name === cluster.primary ? ' (primary)' : ''}
                </option>
              ))}
            </select>
          </Field>
          <Field label="Max rows">
            <input type="number" min={1} max={5000} value={maxRows} onChange={(e) => setMaxRows(Number(e.target.value))} />
          </Field>
        </div>
        <Field label="SQL" hint="One statement. Ctrl+Enter runs it.">
          <textarea className="mono sql" rows={6} value={sql} onChange={(e) => setSQL(e.target.value)} onKeyDown={onKey} spellCheck={false} />
        </Field>
        <div className="actions">
          <button type="submit" className="btn btn-primary" disabled={busy || denied || !sql.trim() || !database}>
            {busy ? <Spinner /> : 'Run'}
          </button>
        </div>
      </form>
      {error && <Alert>{error}</Alert>}
      {result && (
        <>
          <p className="muted">
            {result.command} · {result.rows.length} row{result.rows.length === 1 ? '' : 's'}
            {result.truncated ? ` (stopped at ${result.rows.length})` : ''} · {result.durationMs} ms on {result.instance} (
            {result.primary ? 'primary' : 'replica'}) as {result.role}
          </p>
          {result.columns.length > 0 && (
            <div className="result-scroll">
              <table className="table result-table">
                <thead>
                  <tr>
                    {result.columns.map((c, i) => (
                      <th key={i} title={c.type}>
                        {c.name}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {result.rows.map((row, i) => (
                    <tr key={i}>
                      {row.map((v, j) => (
                        <td key={j} className="mono">
                          {v === null ? <span className="muted">NULL</span> : v}
                        </td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </>
      )}
    </section>
  )
}
