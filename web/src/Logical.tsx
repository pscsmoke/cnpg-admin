import { useState, type FormEvent } from 'react'
import { api, errorText, type Access, type Plan } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { ago, splitList } from './format'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Modal, Spinner, Status } from './ui'

// Logical replication (Publication and Subscription resources) and foreign
// data (fdws and servers on Database resources). Each tab keeps its own
// dialogs; every change only plans and the plan dialog takes it from there.

const REFRESH_MS = 15000

export interface Publication {
  namespace: string
  resource: string
  cluster: string
  name: string
  database: string
  allTables: boolean
  tables?: string[]
  schemas?: string[]
  parameters?: Record<string, string>
  reclaimPolicy: string
  status: string
  message?: string
  created: string
}

export interface Subscription {
  namespace: string
  resource: string
  cluster: string
  name: string
  database: string
  publication: string
  publicationDatabase?: string
  source: string
  sourceHost?: string
  parameters?: Record<string, string>
  reclaimPolicy: string
  status: string
  message?: string
  created: string
}

export interface ReplicationSource {
  name: string
  host?: string
  port?: string
  database?: string
  user?: string
  passwordSecret?: string
  tls: boolean
}

export interface LogicalOverview {
  publications: Publication[]
  subscriptions: Subscription[]
  sources: ReplicationSource[]
  databases: string[]
  walLevel: string
  replica: boolean
  slotSync: boolean
  notes?: string[]
}

function target(p: Publication): string {
  if (p.allTables) return 'all tables'
  return [...(p.schemas ?? []).map((s) => `schema ${s}`), ...(p.tables ?? [])].join(', ')
}

function params(m?: Record<string, string>) {
  const e = Object.entries(m ?? {}).sort(([a], [b]) => a.localeCompare(b))
  return e.length ? e.map(([k, v]) => <div key={k} className="mono sub">{`${k}=${v}`}</div>) : null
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

type LogicalDialog = { kind: 'publication' } | { kind: 'subscription' } | { kind: 'drop'; what: 'publication' | 'subscription'; name: string; resource: string }

export function LogicalTab({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const o = useLoad(() => api<LogicalOverview>(`${base}/logical`), `${base}#${bump}`, REFRESH_MS)
  const [dialog, setDialog] = useState<LogicalDialog>()
  const planned = (p: Plan) => {
    setDialog(undefined)
    onPlanned(p)
  }
  const d = o.data
  return (
    <>
      {o.error && <Alert>{o.error}</Alert>}
      {!d && !o.error && (
        <Empty>
          <Spinner /> Loading logical replication…
        </Empty>
      )}
      {d && (
        <>
          {d.replica && <Alert kind="warn">This is a replica cluster: it is read-only, so it cannot publish or subscribe until it is promoted.</Alert>}
          {d.walLevel !== 'logical' && <Alert kind="warn">wal_level is {d.walLevel}; subscribers can only connect to this cluster with wal_level logical.</Alert>}
          <section className="card">
            <div className="card-head">
              <div>
                <h3>Publications</h3>
                <p className="muted">
                  Tables this cluster offers to subscribers. {d.slotSync ? 'Logical slots are synced to replicas, so subscribers survive a failover.' : ''}
                </p>
              </div>
              <ActionButton access={access?.createPublication} onClick={() => setDialog({ kind: 'publication' })}>
                New publication…
              </ActionButton>
            </div>
            {d.publications.length === 0 ? (
              <Empty>No Publication resources on this cluster.</Empty>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>Publication</th>
                    <th>Database</th>
                    <th>Publishes</th>
                    <th>Status</th>
                    <th>On delete</th>
                    <th>Age</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {d.publications.map((p) => (
                    <tr key={p.resource}>
                      <td>
                        <strong className="mono">{p.name}</strong>
                        <div className="sub mono">{p.resource}</div>
                      </td>
                      <td className="mono">{p.database}</td>
                      <td>
                        {target(p)}
                        {params(p.parameters)}
                      </td>
                      <td>
                        <Status value={p.status} />
                        {p.message && <div className="sub error-text">{p.message}</div>}
                      </td>
                      <td>{p.reclaimPolicy}</td>
                      <td>{ago(p.created)}</td>
                      <td className="right row-actions">
                        <ActionButton small danger access={access?.dropPublication} onClick={() => setDialog({ kind: 'drop', what: 'publication', name: p.name, resource: p.resource })}>
                          Drop…
                        </ActionButton>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>

          <section className="card">
            <div className="card-head">
              <div>
                <h3>Subscriptions</h3>
                <p className="muted">Publications on other servers this cluster copies rows from.</p>
              </div>
              <ActionButton access={access?.createSubscription} onClick={() => setDialog({ kind: 'subscription' })}>
                New subscription…
              </ActionButton>
            </div>
            {d.subscriptions.length === 0 ? (
              <Empty>No Subscription resources on this cluster.</Empty>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>Subscription</th>
                    <th>Database</th>
                    <th>Publication</th>
                    <th>From</th>
                    <th>Status</th>
                    <th>On delete</th>
                    <th>Age</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {d.subscriptions.map((s) => (
                    <tr key={s.resource}>
                      <td>
                        <strong className="mono">{s.name}</strong>
                        <div className="sub mono">{s.resource}</div>
                      </td>
                      <td className="mono">{s.database}</td>
                      <td className="mono">
                        {s.publication}
                        {s.publicationDatabase && <div className="sub">in {s.publicationDatabase}</div>}
                        {params(s.parameters)}
                      </td>
                      <td>
                        <span className="mono">{s.source}</span>
                        {s.sourceHost && <div className="sub mono">{s.sourceHost}</div>}
                      </td>
                      <td>
                        <Status value={s.status} />
                        {s.message && <div className="sub error-text">{s.message}</div>}
                      </td>
                      <td>{s.reclaimPolicy}</td>
                      <td>{ago(s.created)}</td>
                      <td className="right row-actions">
                        <ActionButton small danger access={access?.dropSubscription} onClick={() => setDialog({ kind: 'drop', what: 'subscription', name: s.name, resource: s.resource })}>
                          Drop…
                        </ActionButton>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>

          <section className="card">
            <h3>Sources</h3>
            <p className="muted">
              The cluster's <code>externalClusters</code> entries with connection details: the servers a subscription can connect to.
              Passwords are named, never shown.
            </p>
            {d.sources.length === 0 ? (
              <Empty>None yet. A new subscription from a CNPG cluster adds one.</Empty>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>Source</th>
                    <th>Host</th>
                    <th>Database</th>
                    <th>User</th>
                    <th>Password</th>
                  </tr>
                </thead>
                <tbody>
                  {d.sources.map((s) => (
                    <tr key={s.name}>
                      <td className="mono">{s.name}</td>
                      <td className="mono">
                        {s.host ?? '–'}
                        {s.port && `:${s.port}`}
                        {s.tls && <div className="sub">client certificate</div>}
                      </td>
                      <td className="mono">{s.database ?? '–'}</td>
                      <td className="mono">{s.user ?? '–'}</td>
                      <td className="mono">{s.passwordSecret ? `secret ${s.passwordSecret}` : '–'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            {(d.notes ?? []).map((n) => (
              <p key={n} className="muted sub">
                {n}
              </p>
            ))}
          </section>
        </>
      )}

      {dialog?.kind === 'publication' && d && (
        <Modal title="New publication" onClose={() => setDialog(undefined)} wide>
          <PublicationForm base={base} databases={d.databases} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'subscription' && d && (
        <Modal title="New subscription" onClose={() => setDialog(undefined)} wide>
          <SubscriptionForm base={base} overview={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'drop' && (
        <Modal title={`Drop ${dialog.what} ${dialog.name}`} onClose={() => setDialog(undefined)}>
          <DropForm base={base} what={dialog.what} name={dialog.name} resource={dialog.resource} onPlanned={planned} />
        </Modal>
      )}
    </>
  )
}

function DatabasePicker({ value, onChange, databases }: { value: string; onChange: (v: string) => void; databases: string[] }) {
  return (
    <Field label="Database" hint="Default: the cluster's bootstrap database">
      <input list="logical-dbs" value={value} onChange={(e) => onChange(e.target.value)} placeholder={databases[0] ?? ''} />
      <datalist id="logical-dbs">
        {databases.map((db) => (
          <option key={db} value={db} />
        ))}
      </datalist>
    </Field>
  )
}

type PubTarget = 'tables' | 'all'

function PublicationForm({ base, databases, onPlanned }: { base: string; databases: string[]; onPlanned: (p: Plan) => void }) {
  const [name, setName] = useState('')
  const [database, setDatabase] = useState('')
  const [what, setWhat] = useState<PubTarget>('tables')
  const [tables, setTables] = useState('')
  const [schemas, setSchemas] = useState('')
  const [paramText, setParamText] = useState('')
  const [reclaim, setReclaim] = useState('retain')
  const [formError, setFormError] = useState<string>()
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    setFormError(undefined)
    const p = parseParams(paramText)
    if (typeof p === 'string') return setFormError(p)
    const body: Record<string, unknown> = { name: name.trim(), reclaimPolicy: reclaim }
    if (database.trim()) body.database = database.trim()
    if (what === 'all') body.allTables = true
    else {
      const t = tables.split('\n').map((x) => x.trim()).filter(Boolean)
      if (t.length) body.tables = t
      if (splitList(schemas).length) body.schemas = splitList(schemas)
    }
    if (Object.keys(p).length) body.parameters = p
    submit(`${base}/publications/plan`, body)
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <div className="row">
        <Field label="Publication name">
          <input required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <DatabasePicker value={database} onChange={setDatabase} databases={databases} />
      </div>
      <fieldset>
        <legend>Publish</legend>
        <Radio name="pubtarget" value="tables" current={what} onChange={setWhat}>
          Some tables or schemas
        </Radio>
        <Radio name="pubtarget" value="all" current={what} onChange={setWhat}>
          All tables, including ones created later
        </Radio>
      </fieldset>
      {what === 'tables' && (
        <>
          <Field label="Tables" hint={'One per line: schema.table, "only schema.table" to leave out partitions, add (col, …) for some columns (PostgreSQL 15+)'}>
            <textarea rows={4} className="mono" value={tables} onChange={(e) => setTables(e.target.value)} placeholder={'sales.orders\nsales.items(id, sku, qty)'} />
          </Field>
          <Field label="Schemas" hint="Comma-separated; every table in each (PostgreSQL 15+)">
            <input value={schemas} onChange={(e) => setSchemas(e.target.value)} />
          </Field>
        </>
      )}
      <details className="more">
        <summary>Parameters and reclaim policy</summary>
        <Field label="Parameters" hint="NAME=VALUE per line, such as publish=insert,update">
          <textarea rows={3} className="mono" value={paramText} onChange={(e) => setParamText(e.target.value)} />
        </Field>
        <Field label="When the resource is deleted">
          <select value={reclaim} onChange={(e) => setReclaim(e.target.value)}>
            <option value="retain">Keep the publication (retain)</option>
            <option value="delete">Drop the publication (delete)</option>
          </select>
        </Field>
      </details>
      {formError && <Alert>{formError}</Alert>}
      <Submit busy={busy} error={error} />
    </form>
  )
}

type SubFrom = 'cluster' | 'source'

function SubscriptionForm({ base, overview, onPlanned }: { base: string; overview: LogicalOverview; onPlanned: (p: Plan) => void }) {
  const [name, setName] = useState('')
  const [database, setDatabase] = useState('')
  const [publication, setPublication] = useState('')
  const [pubDB, setPubDB] = useState('')
  const [from, setFrom] = useState<SubFrom>(overview.sources.length ? 'source' : 'cluster')
  const [source, setSource] = useState(overview.sources[0]?.name ?? '')
  const [fromCluster, setFromCluster] = useState('')
  const [user, setUser] = useState('')
  const [secret, setSecret] = useState('')
  const [paramText, setParamText] = useState('')
  const [reclaim, setReclaim] = useState('retain')
  const [formError, setFormError] = useState<string>()
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    setFormError(undefined)
    const p = parseParams(paramText)
    if (typeof p === 'string') return setFormError(p)
    const body: Record<string, unknown> = { name: name.trim(), publication: publication.trim(), reclaimPolicy: reclaim }
    const opt = (k: string, v: string) => v.trim() && (body[k] = v.trim())
    opt('database', database)
    opt('publicationDatabase', pubDB)
    if (from === 'source') opt('source', source)
    else {
      opt('fromCluster', fromCluster)
      opt('sourceUser', user)
      opt('sourceSecret', secret)
    }
    if (Object.keys(p).length) body.parameters = p
    submit(`${base}/subscriptions/plan`, body)
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <div className="row">
        <Field label="Subscription name">
          <input required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <DatabasePicker value={database} onChange={setDatabase} databases={overview.databases} />
      </div>
      <div className="row">
        <Field label="Publication" hint="Its name on the publisher">
          <input required value={publication} onChange={(e) => setPublication(e.target.value)} />
        </Field>
        <Field label="Publisher's database" hint="Default: the one the source connects to">
          <input value={pubDB} onChange={(e) => setPubDB(e.target.value)} />
        </Field>
      </div>
      <fieldset>
        <legend>Subscribe from</legend>
        <Radio name="subfrom" value="cluster" current={from} onChange={setFrom}>
          A CNPG cluster (adds it as a source if needed)
        </Radio>
        <Radio name="subfrom" value="source" current={from} onChange={setFrom}>
          An existing source of this cluster
        </Radio>
      </fieldset>
      {from === 'source' ? (
        overview.sources.length === 0 ? (
          <Alert kind="info">This cluster has no sources yet. Subscribe from a CNPG cluster to add one.</Alert>
        ) : (
          <Field label="Source">
            <select value={source} onChange={(e) => setSource(e.target.value)}>
              {overview.sources.map((s) => (
                <option key={s.name} value={s.name}>
                  {s.name} {s.host ? `(${s.host})` : ''}
                </option>
              ))}
            </select>
          </Field>
        )
      ) : (
        <>
          <Field label="Publishing cluster" hint="NAME in this namespace, or NAMESPACE/NAME">
            <input required value={fromCluster} onChange={(e) => setFromCluster(e.target.value)} />
          </Field>
          <div className="row">
            <Field label="Connect as" hint="Default: postgres (needs superuser access on the publisher)">
              <input value={user} onChange={(e) => setUser(e.target.value)} placeholder="postgres" />
            </Field>
            <Field label="Password Secret" hint={'In this namespace, key "password". Default: PUBLISHER-superuser'}>
              <input value={secret} onChange={(e) => setSecret(e.target.value)} />
            </Field>
          </div>
        </>
      )}
      <details className="more">
        <summary>Parameters and reclaim policy</summary>
        <Field label="Parameters" hint="NAME=VALUE per line, such as copy_data=false or streaming=on">
          <textarea rows={3} className="mono" value={paramText} onChange={(e) => setParamText(e.target.value)} />
        </Field>
        <Field label="When the resource is deleted">
          <select value={reclaim} onChange={(e) => setReclaim(e.target.value)}>
            <option value="retain">Keep the subscription (retain)</option>
            <option value="delete">Drop the subscription (delete)</option>
          </select>
        </Field>
      </details>
      <Alert kind="info">The tables must already exist in the subscriber's database: logical replication copies rows, not definitions.</Alert>
      {formError && <Alert>{formError}</Alert>}
      <Submit busy={busy} error={error} />
    </form>
  )
}

function DropForm({ base, what, name, resource, onPlanned }: { base: string; what: 'publication' | 'subscription'; name: string; resource: string; onPlanned: (p: Plan) => void }) {
  const [keepData, setKeepData] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault()
        submit(`${base}/${what}s/${encodeURIComponent(resource)}/drop/plan`, { keepData })
      }}
    >
      <p>
        The operator runs <code>DROP {what.toUpperCase()} {name}</code> once the <code>{resource}</code> resource is deleted with its
        reclaim policy set to delete.{' '}
        {what === 'subscription' ? 'Replication stops and its slot on the publisher is dropped; copied rows stay.' : 'Subscribers stop receiving changes; no table data is touched.'}
      </p>
      <label className="check">
        <input type="checkbox" checked={keepData} onChange={(e) => setKeepData(e.target.checked)} /> Keep it: delete the resource only and
        leave the {what} in PostgreSQL, unmanaged
      </label>
      <Submit busy={busy} error={error} danger={!keepData} />
    </form>
  )
}

// Foreign data wrappers and servers.

export interface FdwOption {
  name: string
  value: string
  absent?: boolean
}

export interface FdwUsage {
  role: string
  type: 'grant' | 'revoke'
}

export interface Wrapper {
  name: string
  ensure: string
  handler?: string
  validator?: string
  owner?: string
  options?: FdwOption[]
  usage?: FdwUsage[]
  extension: boolean
  status: string
  message?: string
}

export interface ForeignServer {
  name: string
  ensure: string
  fdw: string
  options?: FdwOption[]
  usage?: FdwUsage[]
  status: string
  message?: string
}

export interface ForeignDataEntry {
  namespace: string
  cluster: string
  database: string
  resource: string
  fdws: Wrapper[]
  servers: ForeignServer[]
  extensions?: string[]
}

type FdwDialog =
  | { kind: 'fdw'; database: string; edit?: Wrapper }
  | { kind: 'server'; database: string; wrappers: string[]; edit?: ForeignServer }

function Options({ options }: { options?: FdwOption[] }) {
  const live = (options ?? []).filter((o) => !o.absent)
  if (!live.length) return <span className="muted">–</span>
  return (
    <>
      {live.map((o) => (
        <div key={o.name} className="mono">{`${o.name}=${o.value}`}</div>
      ))}
    </>
  )
}

function Grants({ usage }: { usage?: FdwUsage[] }) {
  if (!usage?.length) return <span className="muted">–</span>
  return (
    <>
      {usage.map((u) => (
        <div key={u.role} className="mono">
          {u.type === 'grant' ? '+' : '−'}
          {u.role}
        </div>
      ))}
    </>
  )
}

export function ForeignDataTab({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const list = useLoad(() => api<ForeignDataEntry[]>(`${base}/foreign-data`), `${base}#${bump}`, REFRESH_MS)
  const [dialog, setDialog] = useState<FdwDialog>()
  const [error, setError] = useState<string>()
  const planned = (p: Plan) => {
    setDialog(undefined)
    onPlanned(p)
  }
  const remove = async (database: string, action: 'removeFdw' | 'removeServer', name: string) => {
    setError(undefined)
    try {
      onPlanned(await api<Plan>(`${base}/foreign-data/plan`, { method: 'POST', body: { action, database, name } }))
    } catch (e) {
      setError(errorText(e))
    }
  }
  return (
    <>
      <section className="card">
        <p className="muted">
          Foreign data wrappers and foreign servers let a database query other servers, such as another PostgreSQL through{' '}
          <code>postgres_fdw</code>. They are declared on each Database resource and the operator applies them. User mappings, which hold
          the remote credentials, are not managed by CNPG: create them with SQL.
        </p>
      </section>
      {error && <Alert>{error}</Alert>}
      {list.error && <Alert>{list.error}</Alert>}
      {!list.data && !list.error && (
        <Empty>
          <Spinner /> Loading databases…
        </Empty>
      )}
      {list.data?.length === 0 && <Empty>No Database resources on this cluster. Declare a database first (Databases tab).</Empty>}
      {list.data?.map((e) => {
        const wrappers = e.fdws.filter((w) => w.ensure !== 'absent').map((w) => w.name)
        return (
          <section className="card" key={e.resource}>
            <div className="card-head">
              <div>
                <h3 className="mono">{e.database}</h3>
                <p className="muted sub">Database {e.resource}</p>
              </div>
              <div className="row-actions">
                <ActionButton access={access?.editForeignData} onClick={() => setDialog({ kind: 'fdw', database: e.database })}>
                  Add wrapper…
                </ActionButton>
                <ActionButton access={access?.editForeignData} onClick={() => setDialog({ kind: 'server', database: e.database, wrappers })}>
                  Add server…
                </ActionButton>
              </div>
            </div>
            {e.fdws.length === 0 && e.servers.length === 0 ? (
              <Empty>No foreign data wrappers or servers.</Empty>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Kind</th>
                    <th>Options</th>
                    <th>USAGE</th>
                    <th>Status</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {e.fdws.map((w) => (
                    <tr key={`fdw-${w.name}`}>
                      <td>
                        <strong className="mono">{w.name}</strong>
                        {w.owner && <div className="sub">owner {w.owner}</div>}
                        {(w.handler || w.validator) && <div className="sub mono">{[w.handler, w.validator].filter(Boolean).join(' · ')}</div>}
                      </td>
                      <td>
                        wrapper
                        {w.extension && <div className="sub">with extension</div>}
                      </td>
                      <td>
                        <Options options={w.options} />
                      </td>
                      <td>
                        <Grants usage={w.usage} />
                      </td>
                      <td>
                        {w.ensure === 'absent' ? <span className="pill pill-neutral">absent</span> : <Status value={w.status} />}
                        {w.message && <div className="sub error-text">{w.message}</div>}
                      </td>
                      <td className="right row-actions">
                        <ActionButton small access={access?.editForeignData} onClick={() => setDialog({ kind: 'fdw', database: e.database, edit: w })}>
                          {w.ensure === 'absent' ? 'Restore…' : 'Edit…'}
                        </ActionButton>
                        {w.ensure !== 'absent' && (
                          <ActionButton small danger access={access?.editForeignData} onClick={() => remove(e.database, 'removeFdw', w.name)}>
                            Drop…
                          </ActionButton>
                        )}
                      </td>
                    </tr>
                  ))}
                  {e.servers.map((s) => (
                    <tr key={`srv-${s.name}`}>
                      <td>
                        <strong className="mono">{s.name}</strong>
                      </td>
                      <td>
                        server
                        <div className="sub mono">via {s.fdw}</div>
                      </td>
                      <td>
                        <Options options={s.options} />
                      </td>
                      <td>
                        <Grants usage={s.usage} />
                      </td>
                      <td>
                        {s.ensure === 'absent' ? <span className="pill pill-neutral">absent</span> : <Status value={s.status} />}
                        {s.message && <div className="sub error-text">{s.message}</div>}
                      </td>
                      <td className="right row-actions">
                        <ActionButton small access={access?.editForeignData} onClick={() => setDialog({ kind: 'server', database: e.database, wrappers, edit: s })}>
                          {s.ensure === 'absent' ? 'Restore…' : 'Edit…'}
                        </ActionButton>
                        {s.ensure !== 'absent' && (
                          <ActionButton small danger access={access?.editForeignData} onClick={() => remove(e.database, 'removeServer', s.name)}>
                            Drop…
                          </ActionButton>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>
        )
      })}

      {dialog?.kind === 'fdw' && (
        <Modal title={dialog.edit ? `Foreign data wrapper ${dialog.edit.name}` : `Add a foreign data wrapper to ${dialog.database}`} onClose={() => setDialog(undefined)} wide>
          <ForeignDataForm base={base} database={dialog.database} kind="fdw" edit={dialog.edit} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'server' && (
        <Modal title={dialog.edit ? `Foreign server ${dialog.edit.name}` : `Add a foreign server to ${dialog.database}`} onClose={() => setDialog(undefined)} wide>
          <ForeignDataForm base={base} database={dialog.database} kind="server" wrappers={dialog.wrappers} edit={dialog.edit} onPlanned={planned} />
        </Modal>
      )}
    </>
  )
}

const SECRET_OPTIONS = ['password', 'passfile', 'sslpassword', 'sslkey', 'secret', 'token']

// ForeignDataForm adds or edits a wrapper or a server. Options and grants
// are edited as text; only the differences are sent.
function ForeignDataForm({
  base,
  database,
  kind,
  wrappers = [],
  edit,
  onPlanned,
}: {
  base: string
  database: string
  kind: 'fdw' | 'server'
  wrappers?: string[]
  edit?: Wrapper | ForeignServer
  onPlanned: (p: Plan) => void
}) {
  const live = (edit?.options ?? []).filter((o) => !o.absent)
  const [name, setName] = useState(edit?.name ?? (kind === 'fdw' ? 'postgres_fdw' : ''))
  const [wrapper, setWrapper] = useState((edit as ForeignServer | undefined)?.fdw ?? wrappers[0] ?? 'postgres_fdw')
  const [optText, setOptText] = useState(live.map((o) => `${o.name}=${o.value}`).join('\n'))
  const [grant, setGrant] = useState((edit?.usage ?? []).filter((u) => u.type === 'grant').map((u) => u.role).join(', '))
  const [revoke, setRevoke] = useState((edit?.usage ?? []).filter((u) => u.type === 'revoke').map((u) => u.role).join(', '))
  const w = kind === 'fdw' ? (edit as Wrapper | undefined) : undefined
  const [handler, setHandler] = useState(w?.handler ?? '')
  const [validator, setValidator] = useState(w?.validator ?? '')
  const [owner, setOwner] = useState(w?.owner ?? '')
  const [noExtension, setNoExtension] = useState(false)
  const [formError, setFormError] = useState<string>()
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    setFormError(undefined)
    const parsed = parseParams(optText)
    if (typeof parsed === 'string') return setFormError(parsed)
    const bad = Object.keys(parsed).find((k) => SECRET_OPTIONS.includes(k.toLowerCase()))
    if (bad) return setFormError(`"${bad}" is a credential: it belongs in a user mapping, not in the Database resource.`)
    const body: Record<string, unknown> = { action: kind === 'fdw' ? 'setFdw' : 'setServer', database, name: name.trim() }
    const old = Object.fromEntries(live.map((o) => [o.name, o.value]))
    const set: Record<string, string> = {}
    for (const [k, v] of Object.entries(parsed)) if (old[k] !== v) set[k] = v
    const unset = Object.keys(old).filter((k) => !(k in parsed))
    if (Object.keys(set).length) body.setOptions = set
    if (unset.length) body.unsetOptions = unset
    const was = (t: string) => (edit?.usage ?? []).filter((u) => u.type === t).map((u) => u.role)
    const g = splitList(grant).filter((r) => !was('grant').includes(r))
    const r = splitList(revoke).filter((x) => !was('revoke').includes(x))
    if (g.length) body.grant = g
    if (r.length) body.revoke = r
    if (kind === 'server') {
      if (!edit || edit.ensure === 'absent') body.fdw = wrapper.trim()
    } else {
      if (handler !== (w?.handler ?? '')) body.handler = handler.trim()
      if (validator !== (w?.validator ?? '')) body.validator = validator.trim()
      if (owner !== (w?.owner ?? '')) body.owner = owner.trim()
      if (!edit && noExtension) body.noExtension = true
    }
    submit(`${base}/foreign-data/plan`, body)
  }

  return (
    <form className="form" onSubmit={onSubmit}>
      <div className="row">
        <Field label={kind === 'fdw' ? 'Wrapper name' : 'Server name'}>
          <input required value={name} disabled={!!edit} onChange={(e) => setName(e.target.value)} />
        </Field>
        {kind === 'server' && (
          <Field label="Foreign data wrapper" hint="Cannot change once created">
            <input required list="fdw-names" value={wrapper} disabled={!!edit && edit.ensure !== 'absent'} onChange={(e) => setWrapper(e.target.value)} />
            <datalist id="fdw-names">
              {wrappers.map((x) => (
                <option key={x} value={x} />
              ))}
            </datalist>
          </Field>
        )}
      </div>
      <Field label="Options" hint={kind === 'server' ? 'NAME=VALUE per line, such as host=…, port=5432, dbname=…. No credentials: those go in a user mapping.' : 'NAME=VALUE per line'}>
        <textarea rows={4} className="mono" value={optText} onChange={(e) => setOptText(e.target.value)} />
      </Field>
      <div className="row">
        <Field label="Grant USAGE to" hint="Roles, comma-separated, or public">
          <input value={grant} onChange={(e) => setGrant(e.target.value)} />
        </Field>
        <Field label="Revoke USAGE from" hint="Roles, comma-separated, or public">
          <input value={revoke} onChange={(e) => setRevoke(e.target.value)} />
        </Field>
      </div>
      {kind === 'fdw' && (
        <details className="more">
          <summary>Handler, validator and owner</summary>
          <div className="row">
            <Field label="Handler" hint="Default: the extension's">
              <input value={handler} onChange={(e) => setHandler(e.target.value)} />
            </Field>
            <Field label="Validator" hint="Default: the extension's">
              <input value={validator} onChange={(e) => setValidator(e.target.value)} />
            </Field>
            <Field label="Owner" hint="Must be a superuser">
              <input value={owner} onChange={(e) => setOwner(e.target.value)} />
            </Field>
          </div>
          {!edit && (
            <label className="check">
              <input type="checkbox" checked={noExtension} onChange={(e) => setNoExtension(e.target.checked)} /> Do not also declare the
              extension of the same name
            </label>
          )}
        </details>
      )}
      {formError && <Alert>{formError}</Alert>}
      <Submit busy={busy} error={error} />
    </form>
  )
}
