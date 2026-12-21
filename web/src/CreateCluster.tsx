import { useEffect, useState, type FormEvent } from 'react'
import { api, type CreateOptions, type Plan } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { useLoad } from './hooks'
import { PlanDialog } from './PlanDialog'
import { href } from './router'
import { CRON_PRESETS, cronHint } from './Schedules'
import { Alert, Field, Spinner } from './ui'

const enc = encodeURIComponent
type Method = '' | 'plugin' | 'volumeSnapshot'

// useDebounced delays a value, so typing a namespace reads it once.
function useDebounced<T>(v: T, ms: number): T {
  const [d, setD] = useState(v)
  useEffect(() => {
    const t = window.setTimeout(() => setD(v), ms)
    return () => window.clearTimeout(t)
  }, [v, ms])
  return d
}

// CreateCluster is the new cluster wizard: pick a preset, override what you
// need, optionally add backups. The server builds the Cluster (and a
// ScheduledBackup), the API server dry-runs them, and the plan dialog asks
// for the name before anything is created.
export function CreateCluster({ contexts, context: initialContext }: { contexts: string[]; context?: string }) {
  const [context, setContext] = useState(initialContext && contexts.includes(initialContext) ? initialContext : contexts[0])
  const [namespace, setNamespace] = useState('default')
  const [name, setName] = useState('')
  const [preset, setPreset] = useState('dev')
  const [instances, setInstances] = useState('')
  const [storageSize, setStorageSize] = useState('')
  const [walSize, setWalSize] = useState('')
  const [storageClass, setStorageClass] = useState('')
  const [major, setMajor] = useState('')
  const [image, setImage] = useState('')
  const [cpu, setCpu] = useState('')
  const [memory, setMemory] = useState('')
  const [database, setDatabase] = useState('')
  const [owner, setOwner] = useState('')
  const [method, setMethod] = useState<Method>('')
  const [objectStore, setObjectStore] = useState('')
  const [snapshotClass, setSnapshotClass] = useState('')
  const [scheduled, setScheduled] = useState(true)
  const [cron, setCron] = useState('0 0 0 * * *')
  const [immediate, setImmediate] = useState(true)
  const [plan, setPlan] = useState<Plan>()
  const { busy, error, submit } = usePlanSubmit(setPlan)

  const ns = useDebounced(namespace.trim(), 400)
  const base = `/api/contexts/${enc(context)}/namespaces/${enc(ns)}`
  const opts = useLoad(() => (ns ? api<CreateOptions>(`${base}/create-options`) : Promise.resolve(undefined)), base)
  const o = opts.data
  const p = o?.presets.find((x) => x.name === preset)
  const denied = o?.access.createCluster && !o.access.createCluster.allowed && !o.access.createCluster.reason?.startsWith('could not ask')
  const scheduleDenied =
    method && scheduled && o?.access.createSchedule && !o.access.createSchedule.allowed && !o.access.createSchedule.reason?.startsWith('could not ask')

  // Keep the chosen object store valid for the namespace.
  useEffect(() => {
    if (o && !o.objectStores.some((s) => s.name === objectStore)) setObjectStore(o.objectStores[0]?.name ?? '')
  }, [o, objectStore])

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    if (denied || scheduleDenied) return
    const body: Record<string, unknown> = { name: name.trim(), preset }
    const str = (k: string, v: string) => v.trim() && (body[k] = v.trim())
    if (instances.trim()) body.instances = Number(instances)
    str('storageSize', storageSize)
    str('walSize', walSize)
    str('storageClass', storageClass)
    if (major) body.postgresMajor = Number(major)
    str('imageName', image)
    str('cpu', cpu)
    str('memory', memory)
    str('database', database)
    str('owner', owner)
    if (method) {
      const b: Record<string, unknown> = { method }
      if (method === 'plugin') b.objectStore = objectStore
      if (method === 'volumeSnapshot' && snapshotClass) b.snapshotClass = snapshotClass
      if (scheduled) {
        b.schedule = cron.trim()
        if (immediate) b.immediate = true
      }
      body.backup = b
    }
    submit(`/api/contexts/${enc(context)}/namespaces/${enc(namespace.trim())}/clusters/plan`, body)
  }

  const done = () => {
    window.location.hash = href({ page: 'cluster', context, namespace: namespace.trim(), name: name.trim(), tab: 'overview' })
  }

  return (
    <main className="page narrow-form">
      <div className="page-head">
        <div>
          <nav className="crumbs" aria-label="Breadcrumb">
            <a href="#/">Fleet</a>
            <span>/</span>
            <span>New cluster</span>
          </nav>
          <h1>New cluster</h1>
          <p className="muted">Start from a preset and change what you need. Nothing is created until you confirm the checked plan.</p>
        </div>
      </div>

      <form className="form" onSubmit={onSubmit}>
        <section className="card form">
          <h2>Where</h2>
          <div className="row">
            <Field label="Context">
              <select value={context} onChange={(e) => setContext(e.target.value)}>
                {contexts.map((c) => (
                  <option key={c}>{c}</option>
                ))}
              </select>
            </Field>
            <Field label="Namespace" hint="Must exist already.">
              <input required value={namespace} onChange={(e) => setNamespace(e.target.value)} pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" />
            </Field>
            <Field label="Cluster name" hint="Lowercase letters, digits and -; up to 50 characters.">
              <input
                required
                autoFocus
                value={name}
                maxLength={50}
                onChange={(e) => setName(e.target.value)}
                pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
                placeholder="orders"
              />
            </Field>
          </div>
          {opts.loading && !o && (
            <p className="muted">
              <Spinner /> Reading the namespace…
            </p>
          )}
          {opts.error && <Alert>{opts.error}</Alert>}
          {denied && <Alert>Kubernetes RBAC does not let you create clusters in {ns}: {o?.access.createCluster.reason}</Alert>}
        </section>

        <section className="card form">
          <h2>Preset</h2>
          <div className="preset-cards" role="radiogroup" aria-label="Preset">
            {(o?.presets ?? []).map((x) => (
              <label key={x.name} className={`preset-card ${preset === x.name ? 'preset-on' : ''}`}>
                <input type="radio" name="preset" value={x.name} checked={preset === x.name} onChange={() => setPreset(x.name)} />
                <span className="preset-title">{x.title}</span>
                <span className="preset-facts">
                  {x.instances} instance{x.instances === 1 ? '' : 's'} · {x.storageSize}
                  {x.walSize ? ` + ${x.walSize} WAL` : ''}
                  {x.syncReplicas ? ' · sync' : ''}
                </span>
                <span className="muted">{x.description}</span>
              </label>
            ))}
          </div>
          <div className="row">
            <Field label="Instances" hint={`Preset: ${p?.instances ?? '–'}`}>
              <input type="number" min={1} max={20} value={instances} onChange={(e) => setInstances(e.target.value)} placeholder={String(p?.instances ?? '')} />
            </Field>
            <Field label="Storage per instance" hint={`Preset: ${p?.storageSize ?? '–'}`}>
              <input value={storageSize} onChange={(e) => setStorageSize(e.target.value)} placeholder={p?.storageSize} />
            </Field>
            <Field label="WAL volume" hint={p?.walSize ? `Preset: ${p.walSize}; "none" keeps WAL on the data volume` : 'Preset: none; a size adds one'}>
              <input value={walSize} onChange={(e) => setWalSize(e.target.value)} placeholder={p?.walSize || 'none'} />
            </Field>
            <Field label="Storage class">
              <select value={storageClass} onChange={(e) => setStorageClass(e.target.value)}>
                <option value="">Cluster default{o?.storageClasses.find((s) => s.default) ? ` (${o.storageClasses.find((s) => s.default)?.name})` : ''}</option>
                {o?.storageClasses.map((s) => (
                  <option key={s.name} value={s.name}>
                    {s.name} · {s.detail}
                  </option>
                ))}
              </select>
            </Field>
          </div>
          <div className="row">
            <Field label="PostgreSQL" hint="A major version uses the community image; or name an image.">
              <select value={major} onChange={(e) => setMajor(e.target.value)} disabled={!!image.trim()}>
                <option value="">Operator default image</option>
                {o?.postgresMajors.map((v) => (
                  <option key={v} value={v}>
                    PostgreSQL {v}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="Image">
              <input className="mono" value={image} onChange={(e) => setImage(e.target.value)} placeholder="ghcr.io/cloudnative-pg/postgresql:18.1" disabled={!!major} />
            </Field>
            <Field label="CPU per instance" hint="Requests = limits.">
              <input value={cpu} onChange={(e) => setCpu(e.target.value)} placeholder="2" />
            </Field>
            <Field label="Memory per instance" hint="Requests = limits.">
              <input value={memory} onChange={(e) => setMemory(e.target.value)} placeholder="4Gi" />
            </Field>
          </div>
          <div className="row">
            <Field label="Application database" hint="Default: app">
              <input value={database} onChange={(e) => setDatabase(e.target.value)} placeholder="app" />
            </Field>
            <Field label="Owner" hint="Default: the database's name. Its password is generated into the NAME-app Secret.">
              <input value={owner} onChange={(e) => setOwner(e.target.value)} placeholder={database || 'app'} />
            </Field>
          </div>
        </section>

        <section className="card form">
          <h2>Backups</h2>
          <div className="radio-row">
            <Radio name="method" value="" current={method} onChange={setMethod}>
              None
            </Radio>
            <Radio name="method" value="plugin" current={method} onChange={setMethod}>
              Barman Cloud plugin <span className="muted">WAL archive + base backups, point-in-time recovery</span>
            </Radio>
            <Radio name="method" value="volumeSnapshot" current={method} onChange={setMethod}>
              Volume snapshots <span className="muted">fast, no point-in-time recovery</span>
            </Radio>
          </div>
          {method === 'plugin' &&
            (o && o.objectStores.length === 0 ? (
              <Alert kind="warn">
                No Barman Cloud <code>ObjectStore</code> in {ns}. Create one (it holds the bucket and its credentials), or use volume snapshots.
              </Alert>
            ) : (
              <Field label="Object store" hint="Retention is set on the ObjectStore. Backups go under the cluster's name.">
                <select value={objectStore} onChange={(e) => setObjectStore(e.target.value)}>
                  {o?.objectStores.map((s) => (
                    <option key={s.name} value={s.name}>
                      {s.name}
                      {s.detail ? ` · ${s.detail}` : ''}
                    </option>
                  ))}
                </select>
              </Field>
            ))}
          {method === 'volumeSnapshot' && (
            <Field label="Snapshot class">
              <select value={snapshotClass} onChange={(e) => setSnapshotClass(e.target.value)}>
                <option value="">The CSI driver's default class</option>
                {o?.snapshotClasses.map((s) => (
                  <option key={s.name} value={s.name}>
                    {s.name} · {s.detail}
                    {s.default ? ' (default)' : ''}
                  </option>
                ))}
              </select>
            </Field>
          )}
          {method && (
            <>
              <label className="check">
                <input type="checkbox" checked={scheduled} onChange={(e) => setScheduled(e.target.checked)} /> Schedule backups
              </label>
              {scheduled && (
                <div className="indent form">
                  <Field label="Schedule (cron)" hint={cronHint(cron)}>
                    <input className="mono" value={cron} onChange={(e) => setCron(e.target.value)} required />
                    <span className="presets">
                      {[['Daily 00:00', '0 0 0 * * *'] as [string, string], ...CRON_PRESETS].map(([label, v]) => (
                        <button type="button" key={v} className={`chip ${cron === v ? 'chip-on' : ''}`} onClick={() => setCron(v)}>
                          {label}
                        </button>
                      ))}
                    </span>
                  </Field>
                  <label className="check">
                    <input type="checkbox" checked={immediate} onChange={(e) => setImmediate(e.target.checked)} /> Take a first backup as soon as the
                    cluster is ready
                  </label>
                </div>
              )}
              {scheduleDenied && <Alert>Kubernetes RBAC does not let you create scheduled backups in {ns}.</Alert>}
            </>
          )}
          {o?.notes?.map((n) => (
            <p key={n} className="muted">
              {n}
            </p>
          ))}
        </section>

        <Submit busy={busy} error={error} label="Check plan" />
      </form>

      {plan && <PlanDialog plan={plan} onClose={() => setPlan(undefined)} onApplied={done} />}
    </main>
  )
}
