import { useState, type FormEvent } from 'react'
import { api, errorText, imageVersion, poolerState, type Access, type Plan, type Pooler, type VersionInfo } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { ago } from './format'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Spinner } from './ui'

// PgBouncer poolers and PostgreSQL upgrades. Every change only plans: the
// server builds it, the API server dry-runs it and the plan dialog asks.

const REFRESH_MS = 15000

const stateTone: Record<string, string> = { active: 'pill-ok', paused: 'pill-neutral', starting: 'pill-neutral', inactive: 'pill-bad', failed: 'pill-bad' }

const typeText = { rw: 'rw · primary', ro: 'ro · replicas', r: 'r · any instance' } as const

export function PoolersCard({
  base,
  access,
  bump,
  onCreate,
  onEdit,
  onPlanned,
}: {
  base: string
  access?: Access
  bump: number
  onCreate: () => void
  onEdit: (p: Pooler) => void
  onPlanned: (p: Plan) => void
}) {
  const list = useLoad(() => api<Pooler[]>(`${base}/poolers`), `${base}#${bump}`, REFRESH_MS)
  const [error, setError] = useState<string>()
  const act = async (p: Pooler, action: 'pause' | 'resume' | 'delete') => {
    setError(undefined)
    try {
      onPlanned(await api<Plan>(`${base}/poolers/${encodeURIComponent(p.name)}/plan`, { method: 'POST', body: { action } }))
    } catch (e) {
      setError(errorText(e))
    }
  }
  return (
    <section className="card">
      <div className="card-head">
        <p className="muted">
          PgBouncer poolers the operator runs in front of the cluster. Clients connect to the pooler's own service on port 5432; the
          operator sets up authentication with the cluster.
        </p>
        <ActionButton access={access?.createPooler} onClick={onCreate}>
          New pooler…
        </ActionButton>
      </div>
      {error && <Alert>{error}</Alert>}
      {list.error && <Alert>{list.error}</Alert>}
      {!list.data ? (
        !list.error && (
          <Empty>
            <Spinner /> Loading poolers…
          </Empty>
        )
      ) : list.data.length === 0 ? (
        <Empty>No Pooler for this cluster. Clients connect to the cluster's services directly.</Empty>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>Pooler</th>
              <th>Routes to</th>
              <th>Pool mode</th>
              <th>Pods</th>
              <th>State</th>
              <th>Parameters</th>
              <th>Age</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {list.data.map((p) => {
              const state = poolerState(p)
              const params = Object.entries(p.parameters ?? {}).sort(([a], [b]) => a.localeCompare(b))
              return (
                <tr key={p.name}>
                  <td>
                    <strong className="mono">{p.name}</strong>
                    <div className="sub mono">
                      {p.service}.{p.namespace}:5432
                    </div>
                  </td>
                  <td>{typeText[p.type] ?? p.type}</td>
                  <td>{p.poolMode}</td>
                  <td>
                    {p.ready}/{p.instances}
                  </td>
                  <td>
                    <span className={`pill ${stateTone[state] ?? 'pill-neutral'}`}>{state}</span>
                    {(p.phaseReason || p.error) && <div className="sub error-text">{p.error || p.phaseReason}</div>}
                  </td>
                  <td className="mono">
                    {params.length ? params.map(([k, v]) => <div key={k}>{`${k}=${v}`}</div>) : <span className="muted">defaults</span>}
                    {p.customAuth && <div className="sub">custom auth query</div>}
                  </td>
                  <td>{ago(p.created)}</td>
                  <td className="right row-actions">
                    <ActionButton small access={access?.editPooler} onClick={() => onEdit(p)}>
                      Edit…
                    </ActionButton>
                    <ActionButton small access={access?.editPooler} onClick={() => act(p, p.paused ? 'resume' : 'pause')}>
                      {p.paused ? 'Resume…' : 'Pause…'}
                    </ActionButton>
                    <ActionButton small danger access={access?.deletePooler} onClick={() => act(p, 'delete')}>
                      Delete…
                    </ActionButton>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      )}
    </section>
  )
}

function parseParams(text: string): Record<string, string> | string {
  const out: Record<string, string> = {}
  for (const line of text.split('\n')) {
    const t = line.trim()
    if (!t || t.startsWith('#')) continue
    const i = t.indexOf('=')
    if (i <= 0) return `"${t}" is not NAME=VALUE`
    out[t.slice(0, i).trim()] = t.slice(i + 1).trim()
  }
  return out
}

// PoolerForm creates a pooler, or edits one when `edit` is given.
export function PoolerForm({ base, cluster, edit, onPlanned }: { base: string; cluster: string; edit?: Pooler; onPlanned: (p: Plan) => void }) {
  const [type, setType] = useState<Pooler['type']>(edit?.type ?? 'rw')
  const [mode, setMode] = useState<Pooler['poolMode']>(edit?.poolMode ?? 'session')
  const [instances, setInstances] = useState(String(edit?.instances ?? 2))
  const [name, setName] = useState('')
  const initialParams = Object.entries(edit?.parameters ?? {})
    .map(([k, v]) => `${k}=${v}`)
    .join('\n')
  const [params, setParams] = useState(initialParams)
  const [paused, setPaused] = useState(false)
  const [formError, setFormError] = useState<string>()
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    setFormError(undefined)
    const parsed = parseParams(params)
    if (typeof parsed === 'string') {
      setFormError(parsed)
      return
    }
    if (edit) {
      const body: Record<string, unknown> = { action: 'edit' }
      if (Number(instances) !== edit.instances) body.instances = Number(instances)
      if (mode !== edit.poolMode) body.poolMode = mode
      const old = edit.parameters ?? {}
      const set: Record<string, string> = {}
      for (const [k, v] of Object.entries(parsed)) if (old[k] !== v) set[k] = v
      const unset = Object.keys(old).filter((k) => !(k in parsed))
      if (Object.keys(set).length) body.set = set
      if (unset.length) body.unset = unset
      submit(`${base}/poolers/${encodeURIComponent(edit.name)}/plan`, body)
      return
    }
    const body: Record<string, unknown> = { type, poolMode: mode, instances: Number(instances) }
    if (name.trim()) body.name = name.trim()
    if (Object.keys(parsed).length) body.parameters = parsed
    if (paused) body.paused = true
    submit(`${base}/poolers/plan`, body)
  }
  const shrinking = edit && Number(instances) < edit.instances
  return (
    <form className="form" onSubmit={onSubmit}>
      {!edit && (
        <fieldset>
          <legend>Routes to</legend>
          {(['rw', 'ro', 'r'] as const).map((t) => (
            <Radio key={t} name="type" value={t} current={type} onChange={setType}>
              {t === 'rw' ? 'rw: the primary (reads and writes)' : t === 'ro' ? 'ro: replicas only (read-only)' : 'r: any instance (reads)'}
            </Radio>
          ))}
        </fieldset>
      )}
      <fieldset>
        <legend>Pool mode</legend>
        <Radio name="mode" value="session" current={mode} onChange={setMode}>
          session: one server connection per client session (safe default)
        </Radio>
        <Radio name="mode" value="transaction" current={mode} onChange={setMode}>
          transaction: one per transaction (more clients, no session state)
        </Radio>
      </fieldset>
      {mode === 'transaction' && (!edit || edit.poolMode !== 'transaction') && (
        <Alert kind="warn">
          Transaction mode breaks session state: SET, advisory locks, LISTEN/NOTIFY and temporary tables do not carry over between
          transactions. Check the applications first.
        </Alert>
      )}
      <div className="row">
        <Field label="PgBouncer pods" hint={edit ? `Now ${edit.instances}.` : '2 or more avoids a single point of failure.'}>
          <input type="number" min={edit ? 0 : 1} max={50} required value={instances} onChange={(e) => setInstances(e.target.value)} />
        </Field>
        {!edit && (
          <Field label="Name" hint={`Default ${cluster}-pooler-${type}; also the service name.`}>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder={`${cluster}-pooler-${type}`} />
          </Field>
        )}
      </div>
      {shrinking && <Alert kind="warn">Clients connected to the removed pods lose their connection and reconnect to the others.</Alert>}
      <Field label="PgBouncer parameters" hint="One NAME=VALUE per line, such as max_client_conn=1000 or default_pool_size=20. CNPG accepts only the settings it knows.">
        <textarea rows={4} className="mono" value={params} onChange={(e) => setParams(e.target.value)} />
      </Field>
      {!edit && (
        <label className="check">
          <input type="checkbox" checked={paused} onChange={(e) => setPaused(e.target.checked)} /> Create it paused
        </label>
      )}
      {formError && <Alert>{formError}</Alert>}
      <Submit busy={busy} error={error} danger={shrinking} />
    </form>
  )
}

export function UpgradeCard({ base, cluster, access, onPlanned }: { base: string; cluster: string; access?: Access; onPlanned: (p: Plan) => void }) {
  const info = useLoad(() => api<VersionInfo>(`${base}/version`), base, REFRESH_MS)
  const v = info.data
  return (
    <>
      <section className="card">
        <h2>PostgreSQL version</h2>
        {info.error && <Alert>{info.error}</Alert>}
        {!v ? (
          !info.error && (
            <Empty>
              <Spinner /> Reading the cluster…
            </Empty>
          )
        ) : (
          <dl className="kv">
            <dt>Runs</dt>
            <dd>
              <strong>PostgreSQL {imageVersion(v.image)}</strong>
            </dd>
            <dt>Image</dt>
            <dd className="mono">{v.image.image || '–'}</dd>
            {v.catalog && (
              <>
                <dt>Image catalog</dt>
                <dd>
                  {v.catalogKind} <code>{v.catalog}</code>
                  {v.catalogMajors?.length ? <span className="muted"> · majors {v.catalogMajors.join(', ')}</span> : null}
                </dd>
              </>
            )}
            {v.dataMajor ? (
              <>
                <dt>Data directory</dt>
                <dd>PostgreSQL {v.dataMajor}</dd>
              </>
            ) : null}
          </dl>
        )}
        {v?.upgrading && <Alert kind="warn">A major upgrade is running, to {v.targetImage}. Ask for the old version to roll it back if it fails.</Alert>}
        {v?.note && <Alert kind="warn">{v.note}. Check the upgrade job's logs.</Alert>}
      </section>
      <section className="card">
        <h2>Upgrade</h2>
        {access?.upgrade && !access.upgrade.allowed && <Alert kind="warn">You cannot change this cluster: {access.upgrade.reason}</Alert>}
        {v && <UpgradeForm base={base} cluster={cluster} info={v} canImport={access?.restore} onPlanned={onPlanned} />}
      </section>
    </>
  )
}

type Method = 'inPlace' | 'import'

function UpgradeForm({
  base,
  cluster,
  info,
  canImport,
  onPlanned,
}: {
  base: string
  cluster: string
  info: VersionInfo
  canImport?: { allowed: boolean; reason?: string }
  onPlanned: (p: Plan) => void
}) {
  const catalog = !!info.catalog
  const [method, setMethod] = useState<Method>('inPlace')
  const [version, setVersion] = useState('')
  const [image, setImage] = useState('')
  const [serverName, setServerName] = useState('')
  const [newName, setNewName] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const cur = info.image.major
  const want = Number((version || image.split(':').pop() || '').split(/[.-]/)[0])
  const major = want > 0 && cur > 0 && want > cur
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = { method }
    if (catalog && method === 'inPlace') body.major = Number(version)
    else if (image.trim()) body.image = image.trim()
    else body.version = version.trim()
    if (method === 'inPlace' && serverName.trim()) body.serverName = serverName.trim()
    if (method === 'import' && newName.trim()) body.newName = newName.trim()
    submit(`${base}/upgrade/plan`, body)
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <fieldset>
        <legend>How</legend>
        <Radio name="method" value="inPlace" current={method} onChange={setMethod}>
          In place: a rolling update for a minor version; for a new major, CNPG stops the cluster and runs pg_upgrade (CNPG 1.26+)
        </Radio>
        <Radio name="method" value="import" current={method} onChange={setMethod}>
          By import (blue/green): a new cluster loads every database and role with pg_dump; {cluster} is not changed
        </Radio>
      </fieldset>
      {method === 'import' && canImport && !canImport.allowed && <Alert kind="warn">You cannot create clusters here: {canImport.reason}</Alert>}
      <div className="row">
        {catalog && method === 'inPlace' ? (
          <Field label="Major version" hint={`From ${info.catalogKind} ${info.catalog}: ${info.catalogMajors?.join(', ') || 'not readable'}. Minor updates happen by changing the catalog.`}>
            <select required value={version} onChange={(e) => setVersion(e.target.value)}>
              <option value="">pick one</option>
              {(info.catalogMajors ?? [])
                .filter((m) => m !== cur)
                .map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
            </select>
          </Field>
        ) : (
          <>
            <Field label="Version" hint={`Such as ${cur ? cur + 1 : 18} or ${cur || 17}.${info.image.minor >= 0 ? info.image.minor + 1 : 7}; keeps the repository and tag suffix.`}>
              <input value={version} disabled={!!image} onChange={(e) => setVersion(e.target.value)} placeholder={cur ? String(cur + 1) : '18'} />
            </Field>
            <Field label="Or a whole image">
              <input className="mono" value={image} onChange={(e) => setImage(e.target.value)} placeholder={info.image.repository ? `${info.image.repository}:…` : ''} />
            </Field>
          </>
        )}
      </div>
      {method === 'inPlace' && (
        <Field label="New archive server name" hint="Major upgrades only. pg_upgrade restarts at timeline 1 with a new system ID; a new server name keeps the old major's WAL and backups clean for recovery.">
          <input value={serverName} onChange={(e) => setServerName(e.target.value)} placeholder={`${cluster}-pg${cur ? cur + 1 : ''}`} />
        </Field>
      )}
      {method === 'import' && (
        <Field label="New cluster name" hint="Default CLUSTER-pgMAJOR. It copies size, storage, resources and parameters, but not backups.">
          <input value={newName} onChange={(e) => setNewName(e.target.value)} placeholder={`${cluster}-pg${want || ''}`} />
        </Field>
      )}
      {method === 'inPlace' && (major || catalog) && (
        <Alert kind="warn">
          A major upgrade takes the whole cluster down, deletes the replicas' volumes and clones them again. Take a backup first. The plan
          lists every pre-check.
        </Alert>
      )}
      <Submit busy={busy} error={error} danger={method === 'inPlace' && (major || catalog)} />
    </form>
  )
}
