import { useState, type FormEvent } from 'react'
import { api, errorText, type Access, type ClusterDetail, type Plan, type Pooler } from './api'
import { splitList } from './format'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Spinner } from './ui'

// Replica cluster creation, OpenTelemetry log export, pooler stats,
// pgbench, and the operator page. Every change only plans: the server builds
// it, the API server dry-runs it and the plan dialog asks.

// ---------- Replica cluster ----------

export function ReplicaCreateForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const [name, setName] = useState(`${cluster.name}-replica`)
  const [namespace, setNamespace] = useState(cluster.namespace)
  const [topology, setTopology] = useState<'distributed' | 'standalone'>('distributed')
  const [replication, setReplication] = useState('')
  const [objectStore, setObjectStore] = useState('')
  const [archiveTo, setArchiveTo] = useState('')
  const [instances, setInstances] = useState('')
  const [keepSource, setKeepSource] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const sameNS = namespace.trim() === cluster.namespace
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/replica/create/plan`, {
      name: name.trim(),
      namespace: namespace.trim(),
      topology,
      replication: replication || undefined,
      objectStore: objectStore.trim() || undefined,
      archiveTo: archiveTo.trim() || undefined,
      instances: instances ? Number(instances) : undefined,
      keepSource: keepSource || undefined,
    })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        A new cluster in continuous recovery from <strong>{cluster.name}</strong>. It copies its spec (image, parameters, instances,
        storage), bootstraps from its object store or with pg_basebackup, then follows it through the WAL archive, streaming, or both.
      </p>
      <div className="grid-2">
        <Field label="Name">
          <input className="mono" value={name} onChange={(e) => setName(e.target.value)} required />
        </Field>
        <Field label="Namespace" hint="Another namespace needs its own ObjectStore pointing at the source's bucket.">
          <input className="mono" value={namespace} onChange={(e) => setNamespace(e.target.value)} required />
        </Field>
      </div>
      <fieldset>
        <legend>Topology</legend>
        <Radio name="topology" value="distributed" current={topology} onChange={setTopology}>
          Distributed: can take over as the primary later, with no data lost (DR)
        </Radio>
        <Radio name="topology" value="standalone" current={topology} onChange={setTopology}>
          Standalone: a read-only copy, promoted once and for good (reporting)
        </Radio>
      </fieldset>
      <div className="grid-2">
        <Field label="Replication" hint="Default: everything that is possible.">
          <select value={replication} onChange={(e) => setReplication(e.target.value)}>
            <option value="">Automatic</option>
            <option value="both">Streaming, falling back to the WAL archive</option>
            <option value="archive">WAL archive only</option>
            <option value="streaming">Streaming only</option>
          </select>
        </Field>
        <Field label="Instances" hint={`Default: the source's (${cluster.instances}).`}>
          <input type="number" min={1} max={20} value={instances} onChange={(e) => setInstances(e.target.value)} />
        </Field>
        <Field label="Source object store" hint={sameNS ? "Default: the source's own ObjectStore." : 'An ObjectStore in the new namespace for the source bucket.'}>
          <input className="mono" value={objectStore} onChange={(e) => setObjectStore(e.target.value)} />
        </Field>
        <Field label="Own WAL archive" hint="ObjectStore this cluster archives to, so the source can follow it after a switch.">
          <input className="mono" value={archiveTo} onChange={(e) => setArchiveTo(e.target.value)} />
        </Field>
      </div>
      {topology === 'distributed' && (
        <label className="check">
          <input type="checkbox" checked={keepSource} onChange={(e) => setKeepSource(e.target.checked)} /> Leave {cluster.name}'s spec alone (by
          default it gets this cluster in <code>spec.externalClusters</code> so it can be demoted to follow it)
        </label>
      )}
      <Submit busy={busy} error={error} />
    </form>
  )
}

// ---------- OpenTelemetry log export ----------

interface OTelSettings {
  endpoint?: string
  protocol?: string
  headersSecret?: string
  caSecret?: string
  insecure?: boolean
  serviceName?: string
}

interface OTelShow {
  kind: string
  namespace: string
  name: string
  status: OTelSettings & { enabled: boolean; other?: string[]; fromConfig?: boolean }
  operator: { version?: string }
  note?: string
}

function olderThan131(v?: string): boolean {
  if (!v) return false
  const [a, b] = v.split('.').map(Number)
  return a < 1 || (a === 1 && b < 31)
}

export function LogExportCard({ path, what, canEdit, bump, onPlanned }: { path: string; what: string; canEdit?: Access[string]; bump: number; onPlanned: (p: Plan) => void }) {
  const cur = useLoad(() => api<OTelShow>(`${path}/otel`), `${path}#${bump}`)
  const [editing, setEditing] = useState(false)
  const [s, setS] = useState<OTelSettings>({ protocol: 'http/protobuf' })
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const st = cur.data?.status
  const start = () => {
    setS({ protocol: 'http/protobuf', ...(st?.enabled ? st : {}) })
    setEditing(true)
  }
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${path}/otel/plan`, {
      settings: {
        endpoint: s.endpoint?.trim(),
        protocol: s.protocol,
        headersSecret: s.headersSecret?.trim() || undefined,
        caSecret: s.caSecret?.trim() || undefined,
        insecure: s.insecure || undefined,
        serviceName: s.serviceName?.trim() || undefined,
      },
    })
  }
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Log export (OpenTelemetry)</h2>
          <p className="muted">
            CloudNativePG 1.31 can also push the {what}'s logs to an OpenTelemetry Collector over OTLP, set by the standard{' '}
            <code>OTEL_*</code> variables. Changing them rolls the pods.
          </p>
        </div>
        {!editing && (
          <div className="toolbar">
            <ActionButton access={canEdit} onClick={start}>
              {st?.enabled ? 'Change…' : 'Set up…'}
            </ActionButton>
            {st?.enabled && (
              <ActionButton access={canEdit} danger onClick={() => submit(`${path}/otel/plan`, { off: true })}>
                Turn off…
              </ActionButton>
            )}
          </div>
        )}
      </div>
      {cur.error && <Alert>{cur.error}</Alert>}
      {!cur.data && !cur.error && (
        <Empty>
          <Spinner /> Loading…
        </Empty>
      )}
      {cur.data && !editing && (
        <dl className="kv">
          <dt>Export</dt>
          <dd>{st?.enabled ? <span className="mono">{st.endpoint}</span> : 'off: standard output only'}</dd>
          {st?.enabled && (
            <>
              <dt>Protocol</dt>
              <dd>{st.protocol || 'http/protobuf'}</dd>
              <dt>Headers</dt>
              <dd className="mono">{st.headersSecret ? `Secret ${st.headersSecret}` : 'none'}</dd>
              <dt>TLS</dt>
              <dd>{st.caSecret ? `CA from Secret ${st.caSecret}` : st.insecure ? 'none (insecure)' : 'system CAs'}</dd>
            </>
          )}
          {st?.other?.length ? (
            <>
              <dt>Also set</dt>
              <dd className="mono">{st.other.join(', ')}</dd>
            </>
          ) : null}
        </dl>
      )}
      {cur.data?.note && <Alert kind="info">{cur.data.note}</Alert>}
      {olderThan131(cur.data?.operator.version) && (
        <Alert kind="warn">The operator is {cur.data?.operator.version}; OTLP log export needs CloudNativePG 1.31 or later.</Alert>
      )}
      {!editing && error && <Alert>{error}</Alert>}
      {editing && (
        <form className="form" onSubmit={onSubmit}>
          <div className="grid-2">
            <Field label="Collector endpoint" hint="https://host:4318 for OTLP/HTTP, :4317 for gRPC.">
              <input className="mono" value={s.endpoint ?? ''} onChange={(e) => setS({ ...s, endpoint: e.target.value })} required />
            </Field>
            <Field label="Protocol">
              <select value={s.protocol} onChange={(e) => setS({ ...s, protocol: e.target.value })}>
                <option value="http/protobuf">http/protobuf</option>
                <option value="grpc">grpc</option>
              </select>
            </Field>
            <Field label="Headers Secret" hint="Holds OTEL_EXPORTER_OTLP_HEADERS, such as Authorization=Bearer%20…">
              <input className="mono" value={s.headersSecret ?? ''} onChange={(e) => setS({ ...s, headersSecret: e.target.value })} />
            </Field>
            <Field label="CA Secret" hint="Holds ca.crt of a collector with a private CA.">
              <input className="mono" value={s.caSecret ?? ''} onChange={(e) => setS({ ...s, caSecret: e.target.value })} />
            </Field>
          </div>
          <Alert kind="warn">
            The records include PostgreSQL and PGAudit entries with statement text and error details. Send them only to a collector you trust,
            over https.
          </Alert>
          <Submit busy={busy} error={error} />
          <button type="button" className="btn btn-secondary" onClick={() => setEditing(false)}>
            Cancel
          </button>
        </form>
      )}
    </section>
  )
}

// ---------- Pooler stats ----------

interface PoolStats {
  database?: string
  user?: string
  clientsActive: number
  clientsWaiting: number
  serversActive: number
  serversIdle: number
  serversUsed: number
  serversLogin: number
  maxWait: number
}

interface PoolerStats {
  name: string
  poolMode: string
  poolSize: number
  maxClients: number
  clients: number
  pods: { pod: string; ready: boolean; clients: number; waiting: number; error?: string }[]
  pools: PoolStats[] | null
  databases: { database: string; queriesPerSecond: number; transactionsPerSecond: number; avgQueryMs: number; avgWaitMs: number }[] | null
  total: PoolStats
  warnings?: string[]
}

const STATS_MS = 10000

export function PoolerInsights({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const list = useLoad(() => api<Pooler[]>(`${base}/poolers`), `${base}#${bump}`)
  const [pick, setPick] = useState<string>()
  const names = (list.data ?? []).map((p) => p.name)
  const name = pick && names.includes(pick) ? pick : names[0]
  if (!name) return null
  const path = `${base}/poolers/${encodeURIComponent(name)}`
  return (
    <>
      {names.length > 1 && (
        <div className="tabs" role="tablist">
          {names.map((n) => (
            <button key={n} type="button" role="tab" aria-selected={n === name} className={`tab ${n === name ? 'tab-on' : ''}`} onClick={() => setPick(n)}>
              {n}
            </button>
          ))}
        </div>
      )}
      <PoolerStatsCard key={path} path={path} name={name} canRead={access?.metrics} />
      <LogExportCard key={`otel:${path}`} path={path} what={`pooler ${name}`} canEdit={access?.editPooler} bump={bump} onPlanned={onPlanned} />
    </>
  )
}

function PoolerStatsCard({ path, name, canRead }: { path: string; name: string; canRead?: Access[string] }) {
  const stats = useLoad(() => api<PoolerStats>(`${path}/stats`), path, STATS_MS)
  const s = stats.data
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Pooler {name}: live stats</h2>
          <p className="muted">From each PgBouncer pod's exporter (port 9127), summed over the pods. Refreshes every 10 seconds.</p>
        </div>
      </div>
      {canRead && !canRead.allowed && <Alert kind="warn">Reading the exporter needs get on pods/proxy: {canRead.reason}</Alert>}
      {stats.error && <Alert>{stats.error}</Alert>}
      {!s ? (
        !stats.error && (
          <Empty>
            <Spinner /> Reading PgBouncer…
          </Empty>
        )
      ) : (
        <>
          <div className="stats">
            <Stat label="Clients" value={`${s.clients}`} sub={`max ${s.maxClients} per pod`} />
            <Stat label="Active" value={`${s.total.clientsActive}`} sub="clients running a query" />
            <Stat label="Waiting" value={`${s.total.clientsWaiting}`} sub={s.total.clientsWaiting ? `oldest ${s.total.maxWait.toFixed(1)}s` : 'for a server connection'} bad={s.total.clientsWaiting > 0} />
            <Stat
              label="Servers"
              value={`${s.total.serversActive + s.total.serversIdle + s.total.serversUsed}`}
              sub={`${s.total.serversActive} active · pool ${s.poolSize}`}
            />
          </div>
          {(s.warnings ?? []).map((w) => (
            <Alert key={w} kind="warn">
              {w}
            </Alert>
          ))}
          {s.pools && s.pools.length > 0 && (
            <table className="table">
              <thead>
                <tr>
                  <th>Database / user</th>
                  <th className="right">Clients active</th>
                  <th className="right">Waiting</th>
                  <th className="right">Servers active</th>
                  <th className="right">Idle</th>
                  <th className="right">Used</th>
                  <th className="right">Max wait</th>
                </tr>
              </thead>
              <tbody>
                {s.pools.map((p) => (
                  <tr key={`${p.database}/${p.user}`}>
                    <td className="mono">
                      {p.database} / {p.user}
                    </td>
                    <td className="right">{p.clientsActive}</td>
                    <td className={`right ${p.clientsWaiting ? 'error-text' : ''}`}>{p.clientsWaiting}</td>
                    <td className="right">{p.serversActive}</td>
                    <td className="right">{p.serversIdle}</td>
                    <td className="right">{p.serversUsed}</td>
                    <td className="right">{p.maxWait.toFixed(1)}s</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {s.databases && s.databases.length > 0 && (
            <table className="table">
              <thead>
                <tr>
                  <th>Database</th>
                  <th className="right">Queries/s</th>
                  <th className="right">Transactions/s</th>
                  <th className="right">Avg query</th>
                  <th className="right">Avg wait</th>
                </tr>
              </thead>
              <tbody>
                {s.databases.map((d) => (
                  <tr key={d.database}>
                    <td className="mono">{d.database}</td>
                    <td className="right">{d.queriesPerSecond.toFixed(1)}</td>
                    <td className="right">{d.transactionsPerSecond.toFixed(1)}</td>
                    <td className="right">{d.avgQueryMs.toFixed(1)} ms</td>
                    <td className="right">{d.avgWaitMs.toFixed(1)} ms</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <table className="table">
            <thead>
              <tr>
                <th>Pod</th>
                <th className="right">Clients</th>
                <th className="right">Waiting</th>
                <th>Read</th>
              </tr>
            </thead>
            <tbody>
              {s.pods.map((p) => (
                <tr key={p.pod}>
                  <td className="mono">{p.pod}</td>
                  <td className="right">{p.clients}</td>
                  <td className="right">{p.waiting}</td>
                  <td className={p.error ? 'error-text' : 'muted'}>{p.error ?? 'ok'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </section>
  )
}

function Stat({ label, value, sub, bad }: { label: string; value: string; sub?: string; bad?: boolean }) {
  return (
    <div className={`stat ${bad ? 'stat-warn' : ''}`}>
      <div className="stat-l">{label}</div>
      <div className="stat-v">{value}</div>
      {sub && <div className="sub">{sub}</div>}
    </div>
  )
}

// ---------- pgbench ----------

export function PgbenchForm({ base, cluster, onPlanned }: { base: string; cluster: ClusterDetail; onPlanned: (p: Plan) => void }) {
  const [init, setInit] = useState(true)
  const [scale, setScale] = useState('10')
  const [clients, setClients] = useState('4')
  const [threads, setThreads] = useState('2')
  const [duration, setDuration] = useState('60s')
  const [readOnly, setReadOnly] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/bench/pgbench/plan`, { init, scale: Number(scale), clients: Number(clients), threads: Number(threads), duration, readOnly })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Runs pgbench once in a Job with {cluster.name}'s own image, against its {readOnly ? '-ro' : '-rw'} service as the application user. The
        result is in the Job's log; the Job is removed a day after it finishes.
      </p>
      <label className="check">
        <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} /> Read-only (select-only script on the replicas)
      </label>
      <label className="check">
        <input type="checkbox" checked={init} onChange={(e) => setInit(e.target.checked)} /> Create and fill the pgbench tables first (drops them if
        they exist)
      </label>
      <div className="grid-2">
        {init && (
          <Field label="Scale" hint={`About ${Number(scale) * 15} MB of data.`}>
            <input type="number" min={1} value={scale} onChange={(e) => setScale(e.target.value)} />
          </Field>
        )}
        <Field label="Clients">
          <input type="number" min={1} value={clients} onChange={(e) => setClients(e.target.value)} />
        </Field>
        <Field label="Threads">
          <input type="number" min={1} value={threads} onChange={(e) => setThreads(e.target.value)} />
        </Field>
        <Field label="Duration" hint="Such as 60s or 5m.">
          <input className="mono" value={duration} onChange={(e) => setDuration(e.target.value)} />
        </Field>
      </div>
      {!readOnly && <Alert kind="warn">pgbench writes as hard as it can: run it where it does not slow production down.</Alert>}
      <Submit busy={busy} error={error} />
    </form>
  )
}

// ---------- Operator page ----------

interface Installed {
  found: boolean
  version?: string
  namespace?: string
  name?: string
  image?: string
  replicas?: number
  managedBy?: string
  status: { text: string; level: string }
  config?: Record<string, string>
  otel?: OTelSettings
  clusters: { total: number; supervised?: string[]; singleInstance?: string[]; inCoreBarman?: string[]; error?: string }
  error?: string
  notes?: string[]
}

interface ManifestResult {
  version: string
  note?: string
  yaml: string
  result: { image: string; kinds: Record<string, number> }
  upgrade: { kind: string; from?: string; to: string; notes?: string[]; warnings?: string[]; releaseNotes?: string[]; apply: string[] }
}

export function OperatorPage({ contexts }: { contexts: string[] }) {
  const [ctx, setCtx] = useState(contexts[0])
  const path = `/api/contexts/${encodeURIComponent(ctx)}/operator`
  const st = useLoad(() => api<{ installed: Installed; latest: string; note?: string }>(path), path)
  const [version, setVersion] = useState('')
  const [namespace, setNamespace] = useState('')
  const [replicas, setReplicas] = useState('')
  const [watch, setWatch] = useState<string>()
  const [inPlace, setInPlace] = useState<'' | 'true' | 'false'>('')
  const [otelEndpoint, setOtelEndpoint] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const [res, setRes] = useState<ManifestResult>()
  const inst = st.data?.installed
  const generate = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(undefined)
    setRes(undefined)
    try {
      setRes(
        await api<ManifestResult>(`${path}/manifest`, {
          method: 'POST',
          body: {
            version: version.trim() || undefined,
            namespace: namespace.trim() || undefined,
            replicas: replicas ? Number(replicas) : undefined,
            watchNamespaces: watch === undefined ? undefined : splitList(watch),
            inPlaceUpdates: inPlace === '' ? undefined : inPlace === 'true',
            otel: otelEndpoint.trim() ? { endpoint: otelEndpoint.trim() } : undefined,
            keepOTel: !otelEndpoint.trim(),
          },
        }),
      )
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }
  const download = () => {
    if (!res) return
    const url = URL.createObjectURL(new Blob([res.yaml], { type: 'application/yaml' }))
    const a = document.createElement('a')
    a.href = url
    a.download = `cnpg-${res.version}.yaml`
    a.click()
    URL.revokeObjectURL(url)
  }
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>CloudNativePG operator</h1>
          <p className="muted">The installed operator, and the manifest that installs or upgrades it. Nothing is applied from here.</p>
        </div>
        {contexts.length > 1 && (
          <select value={ctx} onChange={(e) => setCtx(e.target.value)} aria-label="Context">
            {contexts.map((c) => (
              <option key={c}>{c}</option>
            ))}
          </select>
        )}
      </div>
      <section className="card">
        <h2>Installed in {ctx}</h2>
        {st.error && <Alert>{st.error}</Alert>}
        {!inst ? (
          !st.error && (
            <Empty>
              <Spinner /> Looking for the operator…
            </Empty>
          )
        ) : !inst.found ? (
          <Alert kind="warn">Not found: {inst.error}</Alert>
        ) : (
          <dl className="kv">
            <dt>Version</dt>
            <dd>
              {inst.version} <span className="muted">({inst.status.text})</span>
            </dd>
            {st.data?.latest && (
              <>
                <dt>Newest release</dt>
                <dd>{st.data.latest}</dd>
              </>
            )}
            {inst.namespace && (
              <>
                <dt>Deployment</dt>
                <dd className="mono">
                  {inst.namespace}/{inst.name} · {inst.replicas} replica{inst.replicas === 1 ? '' : 's'}
                </dd>
              </>
            )}
            {inst.managedBy && (
              <>
                <dt>Installed by</dt>
                <dd>{inst.managedBy}</dd>
              </>
            )}
            <dt>Watches</dt>
            <dd className="mono">{inst.config?.WATCH_NAMESPACE || 'all namespaces'}</dd>
            <dt>In-place updates</dt>
            <dd>{inst.config?.ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES === 'true' ? 'on' : 'off: an upgrade rolls every cluster'}</dd>
            <dt>Log export</dt>
            <dd className="mono">{inst.otel?.endpoint ?? 'off'}</dd>
            <dt>Clusters</dt>
            <dd>
              {inst.clusters.error
                ? `could not list: ${inst.clusters.error}`
                : `${inst.clusters.total} (${inst.clusters.supervised?.length ?? 0} supervised, ${inst.clusters.singleInstance?.length ?? 0} single-instance)`}
            </dd>
          </dl>
        )}
        {st.data?.note && <Alert kind="info">{st.data.note}</Alert>}
      </section>

      <section className="card">
        <h2>{inst?.found ? 'Upgrade manifest' : 'Install manifest'}</h2>
        <p className="muted">
          The release's own manifest, with these changes. Settings of the installed operator are kept unless you change them here.
        </p>
        <form className="form" onSubmit={generate}>
          <div className="grid-2">
            <Field label="Version" hint={`A release (1.31.0) or minor line (1.31). Default: newest${st.data?.latest ? ` (${st.data.latest})` : ''}.`}>
              <input className="mono" value={version} onChange={(e) => setVersion(e.target.value)} />
            </Field>
            <Field label="Namespace" hint={`Default: ${inst?.namespace || 'cnpg-system'}.`}>
              <input className="mono" value={namespace} onChange={(e) => setNamespace(e.target.value)} />
            </Field>
            <Field label="Replicas" hint={`Default: ${inst?.replicas || 1}.`}>
              <input type="number" min={1} value={replicas} onChange={(e) => setReplicas(e.target.value)} />
            </Field>
            <Field label="Watched namespaces" hint="Comma-separated; empty watches all. Leave untouched to keep the current setting.">
              <input className="mono" value={watch ?? inst?.config?.WATCH_NAMESPACE ?? ''} onChange={(e) => setWatch(e.target.value)} />
            </Field>
            <Field label="In-place instance manager updates" hint="On: an upgrade does not restart PostgreSQL.">
              <select value={inPlace} onChange={(e) => setInPlace(e.target.value as '' | 'true' | 'false')}>
                <option value="">Keep as is</option>
                <option value="true">On</option>
                <option value="false">Off</option>
              </select>
            </Field>
            <Field label="Operator log export" hint="OTLP collector URL for the operator's own logs (1.31+). Empty keeps the current one.">
              <input className="mono" value={otelEndpoint} onChange={(e) => setOtelEndpoint(e.target.value)} />
            </Field>
          </div>
          {error && <Alert>{error}</Alert>}
          <div className="actions">
            <span className="muted">Writes a manifest to review; nothing is applied.</span>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? 'Writing…' : 'Write manifest'}
            </button>
          </div>
        </form>
        {res && (
          <div className="form">
            <h3>
              {res.upgrade.kind === 'install'
                ? `Install ${res.version}`
                : res.upgrade.kind === 'reapply'
                  ? `Reapply ${res.version}`
                  : `${res.upgrade.kind[0].toUpperCase()}${res.upgrade.kind.slice(1)} ${res.upgrade.from} → ${res.version}`}
            </h3>
            <p className="muted mono">
              {res.result.image} · {Object.values(res.result.kinds).reduce((a, b) => a + b, 0)} objects
            </p>
            {res.note && <Alert kind="info">{res.note}</Alert>}
            {(res.upgrade.warnings ?? []).map((w) => (
              <Alert key={w} kind="warn">
                {w}
              </Alert>
            ))}
            {(res.upgrade.notes ?? []).map((n) => (
              <Alert key={n} kind="info">
                {n}
              </Alert>
            ))}
            {res.upgrade.releaseNotes && res.upgrade.releaseNotes.length > 0 && (
              <p>
                Read the release notes first:{' '}
                {res.upgrade.releaseNotes.map((u) => (
                  <a key={u} href={u} target="_blank" rel="noreferrer" className="mono">
                    {u.replace(/.*\/v/, 'v').replace('.md', '')}{' '}
                  </a>
                ))}
              </p>
            )}
            <p>Apply with:</p>
            <pre className="mono">{res.upgrade.apply.join('\n')}</pre>
            <div className="actions">
              <button type="button" className="btn btn-primary" onClick={download}>
                Download cnpg-{res.version}.yaml
              </button>
            </div>
          </div>
        )}
      </section>
    </div>
  )
}
