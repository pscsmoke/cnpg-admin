import { useState, type FormEvent } from 'react'
import { api, errorText, methodText, type Access, type BackupHealth, type Plan, type Schedule } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { ago, duration, when } from './format'
import { ActionButton, Alert, BackupBadge, Empty, Field } from './ui'

// Backup health and ScheduledBackups. Every change only plans: the server
// builds it, the API server dry-runs it and the plan dialog asks first.

export const CRON_PRESETS: [string, string][] = [
  ['Daily 02:00', '0 0 2 * * *'],
  ['Every 6 hours', '0 0 */6 * * *'],
  ['Hourly', '0 0 * * * *'],
  ['Weekly, Sunday 03:00', '0 0 3 * * 0'],
]

// cronHint explains a six-field schedule, catching the five-field mistake
// before the server does.
export function cronHint(v: string): string {
  const t = v.trim()
  if (!t) return 'Six fields with seconds first, or @daily, @hourly, "@every 6h". Times are in the operator\'s time zone, usually UTC.'
  if (t.startsWith('@')) return 'Descriptor, such as @daily or "@every 6h".'
  const n = t.split(/\s+/).length
  if (n === 5) return `Five fields: CNPG reads the first as seconds. Did you mean "0 ${t}"?`
  if (n !== 6) return 'Needs six fields: second minute hour day-of-month month day-of-week.'
  return 'second minute hour day-of-month month day-of-week'
}

export function BackupHealthCard({ h }: { h: BackupHealth }) {
  const wal =
    h.wal.state === 'ok'
      ? 'archiving'
      : h.wal.state === 'failing'
        ? `failing${h.wal.message ? ': ' + h.wal.message : ''}`
        : h.wal.state === 'off'
          ? 'not configured'
          : 'not reported yet'
  return (
    <section className="card">
      <div className="card-head">
        <h2>
          Backup health <BackupBadge health={h} />
        </h2>
      </div>
      <div className="grid-2">
        <dl className="kv">
          <dt>Methods</dt>
          <dd>{h.methods.length ? h.methods.map(methodText).join(', ') : 'none configured'}</dd>
          {h.objectStore && (
            <>
              <dt>Object store</dt>
              <dd>
                <code>{h.objectStore.name}</code> <span className="muted">server {h.objectStore.serverName}</span>
              </dd>
            </>
          )}
          <dt>WAL archiving</dt>
          <dd className={h.wal.state === 'failing' ? 'error-text' : ''}>{wal}</dd>
          <dt>Retention</dt>
          <dd>{h.retention || <span className="muted">none set</span>}</dd>
        </dl>
        <dl className="kv">
          <dt>Last successful</dt>
          <dd title={when(h.lastSuccessful)}>
            {h.lastSuccessful ? `${ago(h.lastSuccessful)} ago` : 'never'}
            {h.lastSuccessfulName && <span className="muted"> · {h.lastSuccessfulName}</span>}
            <div className="sub">expected within {duration(h.maxAgeSeconds * 1000)}</div>
          </dd>
          {h.lastFailed && (
            <>
              <dt>Last failed</dt>
              <dd title={when(h.lastFailed)}>
                {ago(h.lastFailed)} ago{h.lastFailedName && <span className="muted"> · {h.lastFailedName}</span>}
                {h.lastFailedError && <div className="sub error-text">{h.lastFailedError}</div>}
              </dd>
            </>
          )}
          {h.running && (
            <>
              <dt>Running</dt>
              <dd className="mono">{h.running}</dd>
            </>
          )}
          <dt>Restorable from</dt>
          <dd>{h.firstRecoverability ? when(h.firstRecoverability) : '–'}</dd>
          <dt>Next scheduled</dt>
          <dd title={when(h.nextRun)}>{h.nextRun ? `in ${duration(Date.parse(h.nextRun) - Date.now())}` : '–'}</dd>
        </dl>
      </div>
      {h.issues.length > 0 && (
        <ul className="findings">
          {h.issues.map((i, n) => (
            <li key={n} className={i.level === 'ok' ? 'finding-ok' : ''}>
              {i.level === 'ok' ? <span className="muted">info</span> : <BackupBadge health={{ ...h, level: i.level, issues: [i] }} />}
              <span>{i.text}</span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

export function SchedulesCard({
  base,
  h,
  access,
  onCreate,
  onEdit,
  onPlanned,
}: {
  base: string
  h: BackupHealth
  access?: Access
  onCreate: () => void
  onEdit: (s: Schedule) => void
  onPlanned: (p: Plan) => void
}) {
  const [error, setError] = useState<string>()
  const act = async (s: Schedule, action: 'suspend' | 'resume' | 'delete') => {
    setError(undefined)
    try {
      onPlanned(await api<Plan>(`${base}/schedules/${encodeURIComponent(s.name)}/plan`, { method: 'POST', body: { action } }))
    } catch (e) {
      setError(errorText(e))
    }
  }
  return (
    <section className="card">
      <div className="card-head">
        <h2>Scheduled backups</h2>
        <ActionButton access={access?.createSchedule} onClick={onCreate}>
          New schedule…
        </ActionButton>
      </div>
      {error && <Alert>{error}</Alert>}
      {access?.listSchedules && !access.listSchedules.allowed && (
        <Alert kind="warn">You cannot list ScheduledBackups here: {access.listSchedules.reason}</Alert>
      )}
      {h.schedules.length === 0 ? (
        <Empty>No ScheduledBackup for this cluster. Base backups are only taken by hand.</Empty>
      ) : (
        <table className="table compact">
          <thead>
            <tr>
              <th>Schedule</th>
              <th>Cron</th>
              <th>Method</th>
              <th>State</th>
              <th>Last run</th>
              <th>Next run</th>
              <th>Owner</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {h.schedules.map((s) => (
              <tr key={s.name}>
                <td className="mono">{s.name}</td>
                <td className="mono" title={s.intervalSeconds ? `every ${duration(s.intervalSeconds * 1000)}` : undefined}>
                  {s.schedule}
                </td>
                <td>
                  {s.method}
                  {s.plugin && <div className="sub">{s.plugin}</div>}
                </td>
                <td>
                  <span className={`pill ${s.error ? 'pill-bad' : s.suspended ? 'pill-neutral' : 'pill-ok'}`}>
                    {s.error ? 'error' : s.suspended ? 'suspended' : 'active'}
                  </span>
                  {s.error && <div className="sub error-text">{s.error}</div>}
                </td>
                <td title={when(s.lastSchedule)}>{s.lastSchedule ? `${ago(s.lastSchedule)} ago` : '–'}</td>
                <td title={when(s.nextSchedule)}>
                  {s.nextSchedule && !s.suspended ? `in ${duration(Date.parse(s.nextSchedule) - Date.now())}` : '–'}
                </td>
                <td>{s.backupOwnerReference}</td>
                <td className="right row-actions">
                  <ActionButton small access={access?.editSchedule} onClick={() => onEdit(s)}>
                    Edit…
                  </ActionButton>
                  <ActionButton small access={access?.editSchedule} onClick={() => act(s, s.suspended ? 'resume' : 'suspend')}>
                    {s.suspended ? 'Resume…' : 'Suspend…'}
                  </ActionButton>
                  <ActionButton small danger access={access?.deleteSchedule} onClick={() => act(s, 'delete')}>
                    Delete…
                  </ActionButton>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}

// ScheduleForm creates a schedule, or edits one when `edit` is given.
export function ScheduleForm({
  base,
  cluster,
  h,
  edit,
  onPlanned,
}: {
  base: string
  cluster: string
  h: BackupHealth
  edit?: Schedule
  onPlanned: (p: Plan) => void
}) {
  const methodKey = (m: { method: string; plugin?: string }) => `${m.method}|${m.plugin ?? ''}`
  const [cron, setCron] = useState(edit?.schedule ?? '0 0 2 * * *')
  const [name, setName] = useState('')
  const [method, setMethod] = useState(edit ? methodKey(edit) : '')
  const [target, setTarget] = useState(edit?.target ?? '')
  const [owner, setOwner] = useState(edit?.backupOwnerReference ?? 'none')
  const [snapshot, setSnapshot] = useState<'' | 'online' | 'offline'>(edit?.online === undefined ? '' : edit.online ? 'online' : 'offline')
  const [immediate, setImmediate] = useState(false)
  const [suspended, setSuspended] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const chosen = method || (h.methods[0] ? methodKey(h.methods[0]) : '')
  const isSnapshot = chosen.startsWith('volumeSnapshot|')

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const [m, plugin] = method.split('|')
    if (edit) {
      const body: Record<string, unknown> = { action: 'edit' }
      if (cron.trim() !== edit.schedule) body.schedule = cron.trim()
      if (method && method !== methodKey(edit)) {
        body.method = m
        if (plugin) body.plugin = plugin
      }
      if (target !== (edit.target ?? '')) body.target = target
      if (owner !== edit.backupOwnerReference) body.backupOwnerReference = owner
      if (isSnapshot && snapshot && (snapshot === 'online') !== edit.online) body.online = snapshot === 'online'
      submit(`${base}/schedules/${encodeURIComponent(edit.name)}/plan`, body)
      return
    }
    const body: Record<string, unknown> = { schedule: cron.trim() }
    if (name.trim()) body.name = name.trim()
    if (method) {
      body.method = m
      if (plugin) body.plugin = plugin
    }
    if (target) body.target = target
    if (owner !== 'none') body.backupOwnerReference = owner
    if (isSnapshot && snapshot) body.online = snapshot === 'online'
    if (immediate) body.immediate = true
    if (suspended) body.suspend = true
    submit(`${base}/schedules/plan`, body)
  }

  if (h.methods.length === 0) {
    return (
      <Alert kind="warn">
        {cluster} has no backup method configured. Add the Barman Cloud plugin (an <code>ObjectStore</code> and the plugin in the cluster spec) or
        volume snapshots first.
      </Alert>
    )
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        {edit ? (
          <>
            Patches <code>{edit.name}</code>; only what you change is sent.
          </>
        ) : (
          <>
            Creates a <code>ScheduledBackup</code>. At each scheduled time the operator creates a <code>Backup</code>.
          </>
        )}
      </p>
      <Field label="Schedule (cron)" hint={cronHint(cron)}>
        <input className="mono" value={cron} onChange={(e) => setCron(e.target.value)} required />
        <span className="presets">
          {CRON_PRESETS.map(([label, v]) => (
            <button type="button" key={v} className={`chip ${cron === v ? 'chip-on' : ''}`} onClick={() => setCron(v)}>
              {label}
            </button>
          ))}
        </span>
      </Field>
      <Field label="Method" hint="The methods this cluster is set up for. Volume snapshots give no point-in-time recovery on their own.">
        <select value={method} onChange={(e) => setMethod(e.target.value)}>
          {!edit && <option value="">Cluster default ({methodText(h.methods[0])})</option>}
          {h.methods.map((m) => (
            <option key={methodKey(m)} value={methodKey(m)}>
              {methodText(m)}
            </option>
          ))}
        </select>
      </Field>
      {isSnapshot && (
        <div className="radio-row">
          <Radio name="snapshot" value="" current={snapshot} onChange={setSnapshot}>
            Cluster default
          </Radio>
          <Radio name="snapshot" value="online" current={snapshot} onChange={setSnapshot}>
            Online (hot)
          </Radio>
          <Radio name="snapshot" value="offline" current={snapshot} onChange={setSnapshot}>
            Offline (stops the instance)
          </Radio>
        </div>
      )}
      <Field label="Run on">
        <select value={target} onChange={(e) => setTarget(e.target.value)}>
          <option value="">Cluster default</option>
          <option value="prefer-standby">A standby if there is one</option>
          <option value="primary">The primary</option>
        </select>
      </Field>
      <Field label="Backup owner" hint="What deletes the Backup resources it creates. Data in the object store stays until retention removes it.">
        <select value={owner} onChange={(e) => setOwner(e.target.value)}>
          <option value="none">None: Backups stay until deleted</option>
          <option value="self">This schedule: deleting it deletes its Backups</option>
          <option value="cluster">The cluster: deleting the cluster deletes them</option>
        </select>
      </Field>
      {!edit && (
        <>
          <Field label="Schedule name" hint={`Optional. Default: ${cluster}-backup.`}>
            <input value={name} onChange={(e) => setName(e.target.value)} pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" />
          </Field>
          <label className="check">
            <input type="checkbox" checked={immediate} onChange={(e) => setImmediate(e.target.checked)} /> Also take a backup right away
          </label>
          <label className="check">
            <input type="checkbox" checked={suspended} onChange={(e) => setSuspended(e.target.checked)} /> Create it suspended
          </label>
        </>
      )}
      <Submit busy={busy} error={error} />
    </form>
  )
}
