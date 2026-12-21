import { useState, type FormEvent } from 'react'
import { api, errorText, type Access, type AllLogResult, type ClusterDetail, type Credentials, type LogLine, type LogResult, type Plan } from './api'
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
  const all = instance === '*'
  const q = new URLSearchParams({ tail: String(tail) })
  if (all) q.set('all', 'true')
  else if (instance) q.set('instance', instance)
  if (previous) q.set('previous', 'true')
  const path = `${base}/logs?${q}`
  const logs = useLoad(
    () =>
      all
        ? api<AllLogResult>(path).then(
            (r): LogResult & { errors?: Record<string, string> } => ({ pod: 'every instance', instances: r.instances, lines: r.lines, at: r.at, errors: r.errors }),
          )
        : api<LogResult>(path),
    path,
    follow ? 5000 : 0,
  )
  const failed = (logs.data as { errors?: Record<string, string> } | undefined)?.errors
  const denied = access?.logs && !access.logs.allowed
  const pods = logs.data?.instances?.length ? logs.data.instances : cluster.instanceList.map((i) => i.name)
  return (
    <section className="card">
      <div className="card-head log-controls">
        <Field label="Instance">
          <select value={instance} onChange={(e) => setInstance(e.target.value)}>
            <option value="">Primary ({cluster.primary || 'none'})</option>
            <option value="*">All instances, merged by time</option>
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
      {all && failed && Object.keys(failed).length > 0 && (
        <Alert kind="warn">
          Could not read:{' '}
          {Object.entries(failed)
            .map(([pod, err]) => `${pod} (${err})`)
            .join('; ')}
        </Alert>
      )}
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
            {all ? `${logs.data.instances.join(', ')} · last ${tail} lines of each, merged by time` : logs.data.pod} · {logs.data.lines.length} lines
            · container postgres
          </p>
          <pre className="log" aria-label={`Log of ${logs.data.pod}`}>
            {logs.data.lines.map((l: LogLine, i) => {
              const level = (l.level ?? '').toUpperCase()
              const cls = ['ERROR', 'FATAL', 'PANIC'].includes(level) ? 'log-bad' : ['WARNING', 'WARN'].includes(level) ? 'log-warn' : ''
              return (
                <div key={i} className={cls}>
                  {all && l.pod && <span className="log-pod">{l.pod} │ </span>}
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

// Lifecycle: hibernation, fencing, restarts and replica cluster promotion.

export function HibernateForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const on = cluster.hibernation !== 'on'
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/hibernate/plan`, { on })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      {on ? (
        <>
          <p className="muted">
            Sets <code>cnpg.io/hibernation=on</code>. The operator deletes the primary pod and then the replicas, without a switchover, and
            keeps every volume.
          </p>
          <Alert kind="warn">
            The database is down until you wake it up. WAL archiving and scheduled backups stop while it sleeps.
          </Alert>
        </>
      ) : (
        <p className="muted">
          Sets <code>cnpg.io/hibernation=off</code>. The operator recreates the pods on the kept volumes and the former primary comes back
          as primary.
        </p>
      )}
      <Submit busy={busy} error={error} danger={on} />
    </form>
  )
}

export function DeleteClusterForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/delete/plan`, {})
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Deletes the Cluster resource. Kubernetes then deletes what it owns: the instance pods, the volumes with the PostgreSQL data, the
        services, and the secrets and certificates the operator made.
      </p>
      <Alert kind="error">
        This cannot be undone. <strong>{cluster.name}</strong> and its data go away for good; only backups already in the object store or in
        volume snapshots are kept. The next step lists what is deleted and what is kept, and asks you to type{' '}
        <code>
          {cluster.namespace}/{cluster.name}
        </code>
        .
      </Alert>
      <Submit busy={busy} error={error} danger />
    </form>
  )
}

export function FenceForm({
  base,
  cluster,
  access,
  initial,
  onPlanned,
}: {
  base: string
  cluster: ClusterDetail
  access?: Access
  initial?: string
  onPlanned: (p: Plan) => void
}) {
  const all = cluster.fenced.includes('*')
  const [target, setTarget] = useState(initial ?? cluster.instanceList.find((i) => i.role !== 'primary')?.name ?? '*')
  const fenced = target === '*' ? all : cluster.instanceList.find((i) => i.name === target)?.fenced ?? cluster.fenced.includes(target)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/fence/plan`, { instance: target, on: !fenced })
  }
  const denied = access?.lifecycle && !access.lifecycle.allowed
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Fencing, like <code>kubectl cnpg fencing</code>: PostgreSQL in a fenced instance is shut down while its pod keeps running, so you
        can look inside it. Fencing the primary stops writes and the operator does not fail over.
      </p>
      {denied && <Alert kind="warn">You cannot change this cluster: {access?.lifecycle?.reason}</Alert>}
      {cluster.fencedError && <Alert>{cluster.fencedError}</Alert>}
      <fieldset>
        <legend>Instance</legend>
        {cluster.instanceList.map((i) => (
          <Radio key={i.name} name="fence" value={i.name} current={target} onChange={setTarget}>
            <span className="mono">{i.name}</span> <span className="muted">{i.role}</span>
            {i.fenced && <span className="pill pill-bad">fenced</span>}
          </Radio>
        ))}
        <Radio name="fence" value="*" current={target} onChange={setTarget}>
          Every instance {all && <span className="pill pill-bad">fenced</span>}
        </Radio>
      </fieldset>
      {all && target !== '*' && <Alert kind="info">The whole cluster is fenced. Unfence every instance first, then fence the ones that should stay fenced.</Alert>}
      <Submit busy={busy} error={error} danger={!fenced} label={fenced ? 'Check unfence' : 'Check fence'} />
    </form>
  )
}

export function RestartForm({
  base,
  cluster,
  access,
  initial,
  onPlanned,
}: {
  base: string
  cluster: ClusterDetail
  access?: Access
  initial?: string
  onPlanned: (p: Plan) => void
}) {
  const [target, setTarget] = useState(initial ?? '')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/restart/plan`, target ? { instance: target } : {})
  }
  const check = !target ? access?.lifecycle : target === cluster.primary ? access?.restartPrimary : access?.restartPod
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Like <code>kubectl cnpg restart</code>. A rolling restart does the replicas one at a time, then the primary as the cluster's update
        method says. A replica restarts by deleting its pod; the primary restarts in place, without a switchover.
      </p>
      <fieldset>
        <legend>Restart</legend>
        <Radio name="restart" value="" current={target} onChange={setTarget}>
          Every instance (rolling restart)
        </Radio>
        {cluster.instanceList.map((i) => (
          <Radio key={i.name} name="restart" value={i.name} current={target} onChange={setTarget}>
            <span className="mono">{i.name}</span> <span className="muted">{i.role}</span>
          </Radio>
        ))}
      </fieldset>
      {target && target === cluster.primary && (
        <Alert kind="warn">Writes stop until the primary is back up. To keep writes going, switch over first and restart it as a replica.</Alert>
      )}
      {check && !check.allowed && <Alert kind="warn">Not allowed: {check.reason}</Alert>}
      <Submit busy={busy} error={error} />
    </form>
  )
}

export function DestroyInstanceForm({
  base,
  cluster,
  access,
  initial,
  onPlanned,
}: {
  base: string
  cluster: ClusterDetail
  access?: Access
  initial?: string
  onPlanned: (p: Plan) => void
}) {
  const [target, setTarget] = useState(initial ?? cluster.instanceList.find((i) => i.role !== 'primary')?.name ?? '')
  const [keep, setKeep] = useState('drop')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/destroy/plan`, { instance: target, keepPVC: keep === 'keep' })
  }
  const check = keep === 'keep' ? access?.detachVolume : access?.destroyInstance
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Like <code>kubectl cnpg destroy</code>: deletes the instance's pod and jobs, then deletes its volumes or detaches them from the
        cluster. <code>spec.instances</code> does not change, so the operator creates a new instance with a new name in its place. Use it to
        replace a broken replica; scale down instead if you want one instance fewer.
      </p>
      <fieldset>
        <legend>Instance</legend>
        {cluster.instanceList.map((i) => (
          <Radio key={i.name} name="destroy" value={i.name} current={target} onChange={setTarget}>
            <span className="mono">{i.name}</span> <span className="muted">{i.role}</span>
          </Radio>
        ))}
      </fieldset>
      <fieldset>
        <legend>Volumes</legend>
        <Radio name="keep" value="drop" current={keep} onChange={setKeep}>
          Delete them, with the instance's data
        </Radio>
        <Radio name="keep" value="keep" current={keep} onChange={setKeep}>
          Keep them, detached from the cluster (the operator no longer uses them)
        </Radio>
      </fieldset>
      {target && target === cluster.primary && (
        <Alert kind="warn">
          {target} is the primary: writes stop and the operator fails over to a replica, so recent unreplicated writes can be lost. Switch over
          first to avoid that.
        </Alert>
      )}
      {check && !check.allowed && <Alert kind="warn">Not allowed: {check.reason}</Alert>}
      <Submit busy={busy} error={error} danger label="Check destroy" />
    </form>
  )
}

export function MaintenanceForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const cur = cluster.maintenance
  const [reuse, setReuse] = useState(cur.reusePVC ? 'on' : 'off')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  // Open and reusePVC unchanged: the button ends the window.
  const ending = cur.inProgress && (reuse === 'on') === cur.reusePVC
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/maintenance/plan`, ending ? { inProgress: false } : { inProgress: true, reusePVC: reuse === 'on' })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Like <code>kubectl cnpg maintenance</code>: sets <code>spec.nodeMaintenanceWindow</code> so the nodes under this cluster can be
        drained. CNPG keeps it for clusters on node-local storage and recommends <code>spec.enablePDB</code> for drains on network storage.
      </p>
      {cur.inProgress && (
        <Alert kind="info">
          A maintenance window is open, with reusePVC {cur.reusePVC ? 'on' : 'off'}. End it once the node work is done, or pick the other
          option to change reusePVC.
        </Alert>
      )}
      <fieldset>
        <legend>While a node is drained</legend>
        <Radio name="reuse" value="on" current={reuse} onChange={setReuse}>
          <span>
            Wait for the node and reuse the instance's volume <span className="muted">(reusePVC on; PodDisruptionBudgets removed)</span>
          </span>
        </Radio>
        <Radio name="reuse" value="off" current={reuse} onChange={setReuse}>
          <span>
            Rebuild the instance on another node with a new volume <span className="muted">(reusePVC off; cloned from the primary)</span>
          </span>
        </Radio>
      </fieldset>
      {reuse === 'off' && cluster.instances <= 1 && (
        <Alert kind="warn">With 1 instance and reusePVC off, CNPG still refuses to drain its node, since that would lose the only copy of the data.</Alert>
      )}
      <Submit
        busy={busy}
        error={error}
        danger={!ending}
        label={ending ? 'Check end of window' : cur.inProgress ? 'Check reusePVC change' : 'Check start of window'}
      />
    </form>
  )
}

export function ReplicaClusterForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const t = cluster.topology
  const demote = t.distributed && !t.replica
  const others = (t.externalClusters ?? []).filter((n) => n !== t.self)
  const [to, setTo] = useState(others[0] ?? '')
  const [mode, setMode] = useState<'token' | 'none'>('token')
  const [token, setToken] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    if (demote) submit(`${base}/replica/demote/plan`, { to })
    else if (!t.distributed) submit(`${base}/replica/promote/plan`, {})
    else submit(`${base}/replica/promote/plan`, mode === 'none' ? { withoutToken: true } : { token: token.trim() })
  }
  if (demote) {
    return (
      <form className="form" onSubmit={onSubmit}>
        <p className="muted">
          Step one of moving the primary to another cluster: sets <code>spec.replica.primary</code> and <code>source</code> to the cluster you
          pick. The operator stops writes here, archives the last WAL and writes a demotion token; then promote the other cluster with it.
        </p>
        {others.length === 0 ? (
          <Alert kind="warn">This cluster has no external clusters to hand the primary role to.</Alert>
        ) : (
          <fieldset>
            <legend>New primary cluster</legend>
            {others.map((n) => (
              <Radio key={n} name="to" value={n} current={to} onChange={setTo}>
                <span className="mono">{n}</span>
              </Radio>
            ))}
          </fieldset>
        )}
        {t.demotionToken && (
          <Field label="Demotion token" hint="Already demoted once; this is the token from the last demotion.">
            <input className="mono" readOnly value={t.demotionToken} />
          </Field>
        )}
        <Alert kind="warn">No cluster takes writes until the other one is promoted.</Alert>
        <Submit busy={busy} error={error} danger />
      </form>
    )
  }
  if (!t.distributed) {
    return (
      <form className="form" onSubmit={onSubmit}>
        <p className="muted">
          Sets <code>spec.replica.enabled</code> to false. The cluster leaves continuous recovery from <code>{t.source}</code> and takes writes.
        </p>
        <Alert kind="warn">
          This detaches it for good: turning it back into a replica means rebuilding it. The source keeps running, so make sure applications
          write to only one of them.
        </Alert>
        <Submit busy={busy} error={error} danger />
      </form>
    )
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Sets <code>spec.replica.primary</code> to <code>{t.self}</code>. The primary cluster is now <code>{t.primary}</code>; demote it first,
        then promote this one with its demotion token so no data is lost.
      </p>
      <div className="radio-row">
        <Radio name="mode" value="token" current={mode} onChange={setMode}>
          With the demotion token
        </Radio>
        <Radio name="mode" value="none" current={mode} onChange={setMode}>
          Without a token (failover)
        </Radio>
      </div>
      {mode === 'token' ? (
        <Field label="Promotion token" hint={`status.demotionToken of ${t.primary}. Leave empty to read it from ${t.primary} when it is in this namespace.`}>
          <textarea className="mono" rows={3} value={token} onChange={(e) => setToken(e.target.value)} />
        </Field>
      ) : (
        <Alert kind="warn">
          Promotes at once, without waiting for the rest of {t.primary}'s WAL: recent writes there can be lost and {t.primary} has to be
          rebuilt. Use it when {t.primary} is gone.
        </Alert>
      )}
      <Submit busy={busy} error={error} danger={mode === 'none'} />
    </form>
  )
}
