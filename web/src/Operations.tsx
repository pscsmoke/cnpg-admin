import { useState, type FormEvent } from 'react'
import { api, errorText, type Access, type ClusterDetail, type Credentials, type LogResult, type Plan } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { useLoad } from './hooks'
import { Alert, Empty, Field, Spinner } from './ui'

// Day-to-day operations. Changes only plan, like every other form: the
// server builds the change, the API server dry-runs it and the plan dialog
// asks before applying. Logs and credentials only read.

export function BackupForm({ base, onPlanned }: { base: string; onPlanned: (p: Plan) => void }) {
  const [method, setMethod] = useState('')
  const [target, setTarget] = useState('')
  const [name, setName] = useState('')
  const [snapshot, setSnapshot] = useState<'' | 'online' | 'offline'>('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = {}
    if (method) body.method = method
    if (target) body.target = target
    if (name.trim()) body.name = name.trim()
    if (method === 'volumeSnapshot' && snapshot) body.online = snapshot === 'online'
    submit(`${base}/backup/plan`, body)
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Creates a <code>Backup</code> resource, as <code>kubectl cnpg backup</code> does; the operator takes the backup.
      </p>
      <Field label="Method" hint="Default: what the cluster is set up for (Barman Cloud plugin, then in-core Barman Cloud, then volume snapshots).">
        <select value={method} onChange={(e) => setMethod(e.target.value)}>
          <option value="">Cluster default</option>
          <option value="plugin">Plugin</option>
          <option value="barmanObjectStore">In-core Barman Cloud</option>
          <option value="volumeSnapshot">Volume snapshot</option>
        </select>
      </Field>
      {method === 'volumeSnapshot' && (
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
      <Field label="Backup name" hint="Optional. Default: CLUSTER-YYYYMMDDHHMMSS.">
        <input value={name} onChange={(e) => setName(e.target.value)} pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" />
      </Field>
      <Submit busy={busy} error={error} />
    </form>
  )
}

export function SwitchoverForm({ base, cluster, initial, onPlanned }: { base: string; cluster: ClusterDetail; initial?: string; onPlanned: (p: Plan) => void }) {
  const replicas = cluster.instanceList.filter((i) => i.role !== 'primary')
  const healthy = replicas.filter((i) => i.status === 'healthy')
  const [target, setTarget] = useState(initial ?? healthy[0]?.name ?? '')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/switchover/plan`, { target })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        A planned switchover, like <code>kubectl cnpg promote</code>: the operator shuts <code>{cluster.primary}</code> down cleanly, promotes
        the replica you pick and moves the read-write service. Writes pause for a few seconds.
      </p>
      {replicas.length === 0 ? (
        <Alert kind="warn">This cluster has no replica to switch over to.</Alert>
      ) : (
        <fieldset>
          <legend>New primary</legend>
          {replicas.map((i) => (
            <Radio key={i.name} name="target" value={i.name} current={target} onChange={setTarget}>
              <span className="mono">{i.name}</span> <span className="muted">{i.status}</span>
            </Radio>
          ))}
        </fieldset>
      )}
      <Submit busy={busy} error={error} />
    </form>
  )
}

export function ScaleForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const [n, setN] = useState(String(cluster.instances))
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const want = Number(n)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/scale/plan`, { instances: want })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <Field label="Instances" hint={`Primary plus replicas. Now ${cluster.instances}.`}>
        <input type="number" min={1} max={99} required value={n} onChange={(e) => setN(e.target.value)} />
      </Field>
      {want > 0 && want < cluster.instances && (
        <Alert kind="warn">Scaling down removes the highest-numbered replicas and deletes their volumes. The primary is never removed.</Alert>
      )}
      <Submit busy={busy} error={error} danger={want > 0 && want < cluster.instances} />
    </form>
  )
}

const TAILS = [100, 200, 500, 1000, 2000]

export function Logs({ base, cluster, access }: { base: string; cluster: ClusterDetail; access?: Access }) {
  const [instance, setInstance] = useState('')
  const [tail, setTail] = useState(200)
  const [follow, setFollow] = useState(false)
  const [raw, setRaw] = useState(false)
  const [previous, setPrevious] = useState(false)
  const q = new URLSearchParams({ tail: String(tail) })
  if (instance) q.set('instance', instance)
  if (previous) q.set('previous', 'true')
  const path = `${base}/logs?${q}`
  const logs = useLoad(() => api<LogResult>(path), path, follow ? 5000 : 0)
  const denied = access?.logs && !access.logs.allowed
  const pods = logs.data?.instances?.length ? logs.data.instances : cluster.instanceList.map((i) => i.name)
  return (
    <section className="card">
      <div className="card-head log-controls">
        <Field label="Instance">
          <select value={instance} onChange={(e) => setInstance(e.target.value)}>
            <option value="">Primary ({cluster.primary || 'none'})</option>
            {pods.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </select>
        </Field>
        <Field label="Lines">
          <select value={tail} onChange={(e) => setTail(Number(e.target.value))}>
            {TAILS.map((t) => (
              <option key={t} value={t}>
                last {t}
              </option>
            ))}
          </select>
        </Field>
        <label className="check">
          <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} /> Refresh every 5 s
        </label>
        <label className="check">
          <input type="checkbox" checked={previous} onChange={(e) => setPrevious(e.target.checked)} /> Previous run
        </label>
        <label className="check">
          <input type="checkbox" checked={raw} onChange={(e) => setRaw(e.target.checked)} /> Raw JSON
        </label>
        <button type="button" className="btn btn-secondary" onClick={logs.reload} disabled={logs.loading}>
          {logs.loading ? <Spinner /> : 'Reload'}
        </button>
      </div>
      {denied && <Alert kind="warn">You cannot read pod logs in {cluster.namespace}: {access?.logs?.reason}</Alert>}
      {logs.error && <Alert>{logs.error}</Alert>}
      {!logs.data ? (
        !logs.error && (
          <Empty>
            <Spinner /> Reading the log…
          </Empty>
        )
      ) : logs.data.lines.length === 0 ? (
        <Empty>The log of {logs.data.pod} is empty.</Empty>
      ) : (
        <>
          <p className="sub">
            {logs.data.pod} · {logs.data.lines.length} lines · container postgres
          </p>
          <pre className="log" aria-label={`Log of ${logs.data.pod}`}>
            {logs.data.lines.map((l, i) => {
              const level = (l.level ?? '').toUpperCase()
              const cls = ['ERROR', 'FATAL', 'PANIC'].includes(level) ? 'log-bad' : ['WARNING', 'WARN'].includes(level) ? 'log-warn' : ''
              return (
                <div key={i} className={cls}>
                  {raw ? (
                    l.raw
                  ) : (
                    <>
                      {l.time && <span className="log-time">{l.time} </span>}
                      {l.level && <span className="log-level">{l.level} </span>}
                      {l.logger && <span className="log-logger">{l.logger} </span>}
                      {l.message}
                    </>
                  )}
                </div>
              )
            })}
          </pre>
        </>
      )}
    </section>
  )
}

export function CredentialsPanel({ base, cluster, access }: { base: string; cluster: ClusterDetail; access?: Access }) {
  const [user, setUser] = useState<'app' | 'superuser'>('app')
  const [revealed, setRevealed] = useState<Credentials>()
  const [revealError, setRevealError] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [copied, setCopied] = useState('')
  const masked = useLoad(() => api<Credentials>(`${base}/credentials?user=${user}`), `${base}#${user}`)
  const c = revealed ?? masked.data
  const check = user === 'app' ? access?.appCredentials : access?.superuserCredentials
  const switchUser = (u: 'app' | 'superuser') => {
    setRevealed(undefined)
    setRevealError(undefined)
    setUser(u)
  }
  const reveal = async () => {
    setBusy(true)
    setRevealError(undefined)
    try {
      setRevealed(await api<Credentials>(`${base}/credentials/reveal`, { method: 'POST', body: { user } }))
    } catch (e) {
      setRevealError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  const copy = async (label: string, value: string) => {
    try {
      await navigator.clipboard.writeText(value)
      setCopied(label)
      window.setTimeout(() => setCopied(''), 1500)
    } catch {
      setCopied('')
    }
  }
  const row = (label: string, value?: string, secret?: boolean) =>
    value ? (
      <>
        <dt>{label}</dt>
        <dd className="mono cred-row">
          <span>{value}</span>
          {(!secret || c?.revealed) && (
            <button type="button" className="btn btn-secondary btn-small" onClick={() => copy(label, value)}>
              {copied === label ? 'Copied' : 'Copy'}
            </button>
          )}
        </dd>
      </>
    ) : null
  return (
    <div className="form">
      <div className="radio-row">
        <Radio name="user" value="app" current={user} onChange={switchUser}>
          Application owner
        </Radio>
        <Radio name="user" value="superuser" current={user} onChange={switchUser}>
          Superuser (postgres)
        </Radio>
      </div>
      {check && !check.allowed && <Alert kind="warn">You cannot read this Secret: {check.reason}</Alert>}
      {masked.error && <Alert>{masked.error}</Alert>}
      {!c ? (
        !masked.error && (
          <Empty>
            <Spinner /> Reading the secret…
          </Empty>
        )
      ) : (
        <dl className="kv">
          {row('Secret', c.secret)}
          {row('Username', c.username)}
          {row('Password', c.password, true)}
          {row('Host', c.host.includes('.') ? c.host : `${c.host}.${cluster.namespace}.svc`)}
          {row('Port', c.port)}
          {row('Database', c.dbname)}
          {row('URI', c.uri, true)}
          {row('JDBC URI', c.jdbcURI, true)}
        </dl>
      )}
      {revealError && <Alert>{revealError}</Alert>}
      <div className="actions">
        <span className="muted">
          {c?.revealed ? 'Shown once; closing this hides it again. Each reveal is written to the server’s audit log.' : 'The password is masked.'}
        </span>
        {c && !c.revealed && c.password && (
          <button type="button" className="btn btn-primary" onClick={reveal} disabled={busy}>
            {busy ? 'Reading…' : 'Reveal password'}
          </button>
        )}
        {c?.revealed && (
          <button type="button" className="btn btn-secondary" onClick={() => setRevealed(undefined)}>
            Hide
          </button>
        )}
      </div>
    </div>
  )
}
