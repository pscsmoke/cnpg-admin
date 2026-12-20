import { useEffect, useState, type FormEvent } from 'react'
import { api, type Access, type AuditLog, type AuditResult, type ClusterDetail, type Plan, type QueryAuditInfo } from './api'
import { AuditTable, auditPath } from './Audit'
import { Submit, usePlanSubmit } from './Forms'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Spinner } from './ui'

// The Audit tab of a cluster: pgaudit settings, the statements it logged,
// and what cnpg-admin changed on this cluster.

const CLASS_HELP: Record<string, string> = {
  ddl: 'CREATE, ALTER, DROP',
  role: 'GRANT, REVOKE, CREATE/ALTER ROLE',
  write: 'INSERT, UPDATE, DELETE, TRUNCATE, COPY to',
  read: 'SELECT, COPY from (high volume)',
  function: 'function calls and DO blocks',
  misc: 'DISCARD, FETCH, CHECKPOINT, VACUUM, SET',
  misc_set: 'SET ROLE and other SET commands',
}
const PICKABLE = ['ddl', 'role', 'write', 'read', 'function', 'misc', 'misc_set']

export function QueryAuditCard({ base, access, onPlanned }: { base: string; access?: Access; onPlanned: (p: Plan) => void }) {
  const info = useLoad(() => api<QueryAuditInfo>(`${base}/query-audit`), base)
  const s = info.data?.settings
  const [classes, setClasses] = useState<string[]>([])
  const [custom, setCustom] = useState('')
  const [logParameter, setLogParameter] = useState(false)
  const [logRelation, setLogRelation] = useState(false)
  const [logCatalog, setLogCatalog] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  useEffect(() => {
    if (!info.data) return
    const cur = info.data.settings
    const list = cur.enabled ? cur.classes : info.data.defaultClasses
    setClasses(list.filter((c) => PICKABLE.includes(c)))
    setCustom(list.filter((c) => !PICKABLE.includes(c)).join(', '))
    setLogParameter(cur.enabled && cur.logParameter)
    setLogRelation(cur.enabled && cur.logRelation)
    setLogCatalog(cur.enabled && cur.logCatalog)
  }, [info.data])

  const toggle = (c: string) => setClasses((l) => (l.includes(c) ? l.filter((x) => x !== c) : [...l, c]))
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const extra = custom.split(',').map((x) => x.trim()).filter(Boolean)
    submit(`${base}/query-audit/plan`, { classes: [...classes, ...extra], logParameter, logRelation, logCatalog })
  }
  const denied = access?.editCluster && !access.editCluster.allowed

  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Query audit (pgaudit)</h2>
          <p className="muted">
            pgaudit logs the statements of the chosen classes to each instance's log. Turning it on or off restarts PostgreSQL
            (CNPG loads the library and creates the extension); changing classes does not. The image must include pgaudit; CNPG's
            standard images do.
          </p>
        </div>
        {s?.enabled && (
          <ActionButton access={access?.editCluster} danger onClick={() => submit(`${base}/query-audit/plan`, { off: true })}>
            Turn off…
          </ActionButton>
        )}
      </div>
      {info.error && <Alert>{info.error}</Alert>}
      {denied && <Alert kind="warn">You cannot change this cluster: {access?.editCluster?.reason}</Alert>}
      {!s ? (
        !info.error && (
          <Empty>
            <Spinner /> Reading settings…
          </Empty>
        )
      ) : (
        <>
          <dl className="kv">
            <dt>Status</dt>
            <dd>{s.enabled ? <strong>on</strong> : <span className="muted">off</span>}</dd>
            {s.enabled && (
              <>
                <dt>Classes</dt>
                <dd className="mono">{s.classes.join(', ') || 'none (loaded, logs nothing)'}</dd>
              </>
            )}
            {s.logStatement && (
              <>
                <dt>log_statement</dt>
                <dd className="mono">{s.logStatement}</dd>
              </>
            )}
          </dl>
          <form onSubmit={onSubmit}>
            <Field label="Statement classes to audit">
              <span className="class-picks">
                {PICKABLE.map((c) => (
                  <label key={c} className="check" title={CLASS_HELP[c]}>
                    <input type="checkbox" checked={classes.includes(c)} onChange={() => toggle(c)} /> <code>{c}</code>
                    <span className="sub">{CLASS_HELP[c]}</span>
                  </label>
                ))}
              </span>
            </Field>
            <Field label="Or classes as text" hint={'Such as "all, -misc": "all" with exclusions. Added to the boxes above.'}>
              <input value={custom} onChange={(e) => setCustom(e.target.value)} placeholder="all, -misc" />
            </Field>
            <div className="class-picks">
              <label className="check">
                <input type="checkbox" checked={logParameter} onChange={(e) => setLogParameter(e.target.checked)} /> Log bind parameters
              </label>
              <label className="check">
                <input type="checkbox" checked={logRelation} onChange={(e) => setLogRelation(e.target.checked)} /> One line per table touched
              </label>
              <label className="check">
                <input type="checkbox" checked={logCatalog} onChange={(e) => setLogCatalog(e.target.checked)} /> Include pg_catalog-only
                statements (noisy)
              </label>
            </div>
            <Submit busy={busy} error={error} label={s.enabled ? 'Check change' : 'Check: turn on'} />
          </form>
        </>
      )}
    </section>
  )
}

const SINCE: [string, string][] = [
  ['', 'what the pods kept'],
  ['15m', 'last 15 minutes'],
  ['1h', 'last hour'],
  ['24h', 'last 24 hours'],
]

export function StatementsCard({ base, cluster, access }: { base: string; cluster: ClusterDetail; access?: Access }) {
  const [f, setF] = useState({ instance: '', since: '1h', class: '', user: '', database: '', command: '', contains: '' })
  const set = (k: keyof typeof f) => (v: string) => setF((o) => ({ ...o, [k]: v }))
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(f)) if (v) p.set(k, v)
  const path = `${base}/query-audit/logs?${p}`
  const logs = useLoad(() => api<AuditResult>(path), path)
  const denied = access?.logs && !access.logs.allowed
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Audited statements</h2>
          <p className="muted">pgaudit lines from every instance's log, newest first. Pod logs are short-lived; ship them to a log store to keep them.</p>
        </div>
        <button type="button" className="btn btn-secondary" onClick={logs.reload} disabled={logs.loading}>
          {logs.loading ? <Spinner /> : 'Reload'}
        </button>
      </div>
      <div className="filters">
        <Field label="Instance">
          <select value={f.instance} onChange={(e) => set('instance')(e.target.value)}>
            <option value="">every instance</option>
            {cluster.instanceList.map((i) => (
              <option key={i.name} value={i.name}>
                {i.name}
              </option>
            ))}
          </select>
        </Field>
        <Field label="When">
          <select value={f.since} onChange={(e) => set('since')(e.target.value)}>
            {SINCE.map(([v, l]) => (
              <option key={v} value={v}>
                {l}
              </option>
            ))}
          </select>
        </Field>
        <Field label="Class">
          <select value={f.class} onChange={(e) => set('class')(e.target.value)}>
            {['', 'DDL', 'ROLE', 'WRITE', 'READ', 'FUNCTION', 'MISC', 'MISC_SET'].map((c) => (
              <option key={c} value={c}>
                {c || 'any'}
              </option>
            ))}
          </select>
        </Field>
        <Field label="User">
          <input value={f.user} onChange={(e) => set('user')(e.target.value)} />
        </Field>
        <Field label="Database">
          <input value={f.database} onChange={(e) => set('database')(e.target.value)} />
        </Field>
        <Field label="Command">
          <input value={f.command} onChange={(e) => set('command')(e.target.value)} placeholder="DROP TABLE" />
        </Field>
        <Field label="Text">
          <input value={f.contains} onChange={(e) => set('contains')(e.target.value)} placeholder="in statement or object" />
        </Field>
      </div>
      {denied && <Alert kind="warn">You cannot read pod logs in {cluster.namespace}: {access?.logs?.reason}</Alert>}
      {logs.error && <Alert>{logs.error}</Alert>}
      {logs.data?.errors.map((e) => (
        <Alert kind="warn" key={e}>
          {e}
        </Alert>
      ))}
      {!logs.data ? (
        !logs.error && (
          <Empty>
            <Spinner /> Reading instance logs…
          </Empty>
        )
      ) : logs.data.entries.length === 0 ? (
        <Empty>No audited statements in {logs.data.scanned} log lines. Is query audit on, and do the filters match?</Empty>
      ) : (
        <>
          <table className="table compact">
            <thead>
              <tr>
                <th>Time</th>
                <th>Instance</th>
                <th>User</th>
                <th>Database</th>
                <th>Class</th>
                <th>Command</th>
                <th>Object</th>
                <th>Statement</th>
              </tr>
            </thead>
            <tbody>
              {logs.data.entries.map((e, i) => (
                <tr key={i} className={e.class === 'ROLE' || e.command.startsWith('DROP') ? 'row-failed' : ''}>
                  <td>{e.time}</td>
                  <td className="mono">{e.pod}</td>
                  <td>{e.user}</td>
                  <td>{e.database}</td>
                  <td className="mono">{e.class}</td>
                  <td className="mono">{e.command}</td>
                  <td className="mono">{e.objectName || '–'}</td>
                  <td>
                    <div className="stmt">{e.statement}</div>
                    {e.parameter && !e.parameter.startsWith('<') && <div className="sub">params: {e.parameter}</div>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <p className="sub">
            {logs.data.entries.length} statement(s) from {logs.data.scanned} log lines.
          </p>
        </>
      )}
    </section>
  )
}

export function ClusterAdminAudit({ context, namespace, name, bump }: { context: string; namespace: string; name: string; bump: number }) {
  const path = auditPath({ context, namespace, cluster: name, limit: 50 })
  const log = useLoad(() => api<AuditLog>(path), `${path}#${bump}`)
  return (
    <section className="card">
      <h2>Changes made with cnpg-admin</h2>
      <p className="muted">From this machine's audit log: every change and password reveal on {name}, from the CLI, TUI and web.</p>
      {log.error && <Alert>{log.error}</Alert>}
      {!log.data ? (
        !log.error && (
          <Empty>
            <Spinner /> Reading the audit log…
          </Empty>
        )
      ) : log.data.records.length === 0 ? (
        <Empty>{log.data.path ? 'Nothing recorded for this cluster yet.' : 'The audit log is off.'}</Empty>
      ) : (
        <AuditTable records={log.data.records} showCluster={false} />
      )}
    </section>
  )
}
