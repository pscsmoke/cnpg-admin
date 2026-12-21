import { useState, type FormEvent } from 'react'
import { api, type Access, type MaintenanceList, type Plan } from './api'
import { Submit, usePlanSubmit } from './Forms'
import { ago, splitList } from './format'
import { useLoad } from './hooks'
import { Alert, Empty, Field, Spinner } from './ui'

// Database maintenance: VACUUM, ANALYZE and REINDEX as a Kubernetes Job now,
// or a CronJob on a schedule. The Job runs vacuumdb or reindexdb from the
// cluster's image; cnpg-admin sends no SQL itself.

const TASKS: Record<string, string> = {
  vacuum: 'VACUUM ANALYZE: reclaim dead rows and refresh statistics',
  analyze: 'ANALYZE only: refresh planner statistics',
  reindex: 'REINDEX CONCURRENTLY: rebuild bloated indexes',
  freeze: 'VACUUM FREEZE: ahead of transaction ID wraparound',
  'vacuum-full': 'VACUUM FULL: rewrite tables (exclusive lock)',
}

export function MaintenanceCard({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const list = useLoad(() => api<MaintenanceList>(`${base}/db-maintenance`), `${base}#${bump}`)
  const [task, setTask] = useState('vacuum')
  const [databases, setDatabases] = useState('')
  const [tables, setTables] = useState('')
  const [jobs, setJobs] = useState('')
  const [scheduled, setScheduled] = useState(false)
  const [schedule, setSchedule] = useState('0 3 * * 0')
  const [timeZone, setTimeZone] = useState('')
  const [asApp, setAsApp] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const del = usePlanSubmit(onPlanned)
  const denied = access?.createJob && !access.createJob.allowed ? access.createJob : undefined
  const cronDenied = access?.createCronJob && !access.createCronJob.allowed ? access.createCronJob : undefined

  const send = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = { task }
    const dbs = splitList(databases)
    if (dbs.length) body.databases = dbs
    const t = splitList(tables)
    if (t.length) body.tables = t
    if (jobs.trim()) body.jobs = Number(jobs)
    if (asApp) body.asApp = true
    if (scheduled) {
      body.schedule = schedule.trim()
      if (timeZone.trim()) body.timeZone = timeZone.trim()
    }
    submit(`${base}/db-maintenance/plan`, body)
  }

  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Maintenance</h2>
          <p className="muted">
            VACUUM, ANALYZE and REINDEX run as a Kubernetes Job with the cluster's own <code>vacuumdb</code> or <code>reindexdb</code>, now or on a
            schedule. Output is in the Job's log.
          </p>
        </div>
      </div>
      {list.error && <Alert>{list.error}</Alert>}
      {!list.data && !list.error && (
        <Empty>
          <Spinner /> Reading maintenance runs…
        </Empty>
      )}
      {list.data && list.data.runs.length > 0 && (
        <table className="table compact">
          <thead>
            <tr>
              <th>Name</th>
              <th>Task</th>
              <th>State</th>
              <th>Schedule</th>
              <th>Last run</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {list.data.runs.map((r) => (
              <tr key={r.kind + r.name}>
                <td className="mono">{r.name}</td>
                <td>{r.task}</td>
                <td>{r.suspended ? 'suspended' : r.state}</td>
                <td className="mono">{r.schedule ? `${r.schedule}${r.timeZone ? ` ${r.timeZone}` : ''}` : r.owner ? `from ${r.owner}` : '–'}</td>
                <td>
                  {r.kind === 'CronJob'
                    ? r.lastRun
                      ? `${ago(r.lastRun)}${r.lastSuccess ? `, last success ${ago(r.lastSuccess)}` : ''}`
                      : 'not yet'
                    : r.started
                      ? ago(r.started)
                      : '–'}
                </td>
                <td>
                  <button type="button" className="btn btn-small" disabled={del.busy} onClick={() => del.submit(`${base}/db-maintenance/delete/plan`, { name: r.name })}>
                    Delete…
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {list.data && list.data.runs.length === 0 && <p className="muted">No maintenance runs or schedules yet.</p>}
      {del.error && <Alert>{del.error}</Alert>}
      {denied && <Alert kind="warn">You cannot create Jobs here: {denied.reason ?? 'Kubernetes RBAC denies it'}.</Alert>}
      <form className="form" onSubmit={send}>
        <Field label="Task">
          <select value={task} onChange={(e) => setTask(e.target.value)}>
            {(list.data?.tasks ?? Object.keys(TASKS)).map((t) => (
              <option key={t} value={t}>
                {TASKS[t] ?? t}
              </option>
            ))}
          </select>
        </Field>
        <div className="grid-2">
          <Field label="Databases" hint="Comma-separated. Empty: every database as the superuser, or the application database.">
            <input className="mono" value={databases} onChange={(e) => setDatabases(e.target.value)} spellCheck={false} />
          </Field>
          <Field label="Tables" hint="Optional, schema.table, in one database.">
            <input className="mono" value={tables} onChange={(e) => setTables(e.target.value)} spellCheck={false} />
          </Field>
          <Field label="Parallel connections">
            <input type="number" min={1} max={32} value={jobs} onChange={(e) => setJobs(e.target.value)} placeholder="1" />
          </Field>
        </div>
        <label className="check">
          <input type="checkbox" checked={asApp} onChange={(e) => setAsApp(e.target.checked)} /> Run as the application user instead of the superuser
        </label>
        <label className="check">
          <input type="checkbox" checked={scheduled} onChange={(e) => setScheduled(e.target.checked)} /> Repeat on a schedule (CronJob)
        </label>
        {scheduled && (
          <div className="grid-2 indent">
            <Field label="Schedule" hint="Five cron fields (minute hour day month weekday), or @daily, @weekly.">
              <input className="mono" value={schedule} onChange={(e) => setSchedule(e.target.value)} required />
            </Field>
            <Field label="Time zone" hint="IANA name, such as Europe/Berlin. Empty: the cluster's default.">
              <input className="mono" value={timeZone} onChange={(e) => setTimeZone(e.target.value)} />
            </Field>
          </div>
        )}
        {scheduled && cronDenied && <Alert kind="warn">You cannot create CronJobs here: {cronDenied.reason ?? 'Kubernetes RBAC denies it'}.</Alert>}
        {task === 'vacuum-full' && (
          <Alert kind="warn">VACUUM FULL locks each table against reads and writes while it is rewritten. Name tables and use a maintenance window.</Alert>
        )}
        <Submit busy={busy} error={error} danger={task === 'vacuum-full'} />
      </form>
    </section>
  )
}
