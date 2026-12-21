import { useState, type FormEvent } from 'react'
import { api, type Access, type ExtensionsInfo, type Plan } from './api'
import { Submit, usePlanSubmit } from './Forms'
import { splitList } from './format'
import { useLoad } from './hooks'
import { Alert, Empty, Field, Spinner } from './ui'

// Image volume extensions (spec.postgresql.extensions, PostgreSQL 18+):
// each extension's files come from its own image, mounted at
// /extensions/NAME. The form only plans; the plan dialog asks first.

export function ExtensionsCard({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const info = useLoad(() => api<ExtensionsInfo>(`${base}/extensions`), `${base}#${bump}`)
  const x = info.data
  const [name, setName] = useState('')
  const [image, setImage] = useState('')
  const [preload, setPreload] = useState('')
  const [database, setDatabase] = useState('')
  const [create, setCreate] = useState('')
  const add = usePlanSubmit(onPlanned)
  const remove = usePlanSubmit(onPlanned)
  if (!x) {
    return info.error ? (
      <Alert>{info.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading extensions…
      </Empty>
    )
  }
  const denied = access?.editCluster && !access.editCluster.allowed ? access.editCluster : undefined
  const offered = x.offered ?? []
  const fromCatalog = offered.some((o) => o.name === name.trim())
  const send = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = { name: name.trim() }
    if (image.trim()) body.image = image.trim()
    const libs = splitList(preload)
    if (libs.length) body.preload = libs
    if (database) {
      body.database = database
      if (create.trim()) body.create = create.trim()
    }
    add.submit(`${base}/extensions/plan`, body)
  }
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Extensions</h2>
          <p className="muted">
            <code>spec.postgresql.extensions</code>
            {x.major ? ` · PostgreSQL ${x.major}` : ''}
            {x.catalog ? ` · catalog ${x.catalog}` : ''}. Each image is mounted read-only at <code>/extensions/NAME</code>; adding or removing one is a
            rolling update.
          </p>
        </div>
      </div>
      {(x.warnings ?? []).map((w) => (
        <Alert key={w} kind="warn">
          {w}
        </Alert>
      ))}
      {x.items.length > 0 ? (
        <table className="table compact">
          <thead>
            <tr>
              <th>Name</th>
              <th>Image</th>
              <th>Source</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {x.items.map((e) => (
              <tr key={e.name}>
                <td className="mono">{e.name}</td>
                <td className="mono">{e.image || e.resolved || '–'}</td>
                <td>{e.source}</td>
                <td>
                  <button
                    type="button"
                    className="btn btn-small"
                    disabled={remove.busy || !!denied}
                    onClick={() => remove.submit(`${base}/extensions/remove/plan`, { name: e.name })}
                  >
                    Remove…
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="muted">No extension images mounted.</p>
      )}
      {remove.error && <Alert>{remove.error}</Alert>}
      {(x.preload ?? []).length > 0 && (
        <p className="muted">
          shared_preload_libraries: <code>{(x.preload ?? []).join(', ')}</code>
        </p>
      )}
      {(x.databases ?? []).some((d) => (d.extensions ?? []).length > 0) && (
        <p className="muted">
          Created in databases:{' '}
          {(x.databases ?? [])
            .filter((d) => (d.extensions ?? []).length > 0)
            .map((d) => `${d.database} (${(d.extensions ?? []).join(', ')})`)
            .join('; ')}
        </p>
      )}
      {denied && <Alert kind="warn">You cannot change this cluster: {denied.reason ?? 'Kubernetes RBAC denies patching it'}.</Alert>}
      {x.supported && (
        <form className="form" onSubmit={send}>
          <div className="grid-2">
            <Field label="Name" hint={offered.length ? `The catalog offers ${offered.map((o) => o.name).join(', ')}.` : 'Lowercase, such as pgvector.'}>
              <input className="mono" value={name} onChange={(e) => setName(e.target.value)} list="cnpg-offered-ext" spellCheck={false} required />
              <datalist id="cnpg-offered-ext">
                {offered.map((o) => (
                  <option key={o.name} value={o.name} />
                ))}
              </datalist>
            </Field>
            <Field label="Image" hint={fromCatalog ? 'Leave empty to use the catalog image.' : 'Must match the PostgreSQL major, OS and CPU architecture.'}>
              <input
                className="mono"
                value={image}
                onChange={(e) => setImage(e.target.value)}
                placeholder="ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie"
                spellCheck={false}
              />
            </Field>
            <Field label="Preload libraries" hint="Only for modules loaded at server start; comma-separated.">
              <input className="mono" value={preload} onChange={(e) => setPreload(e.target.value)} spellCheck={false} />
            </Field>
            <Field label="Also create it in database" hint="Through the database's Database object (CREATE EXTENSION).">
              <select value={database} onChange={(e) => setDatabase(e.target.value)}>
                <option value="">No</option>
                {(x.databases ?? []).map((d) => (
                  <option key={d.object} value={d.database}>
                    {d.database}
                  </option>
                ))}
              </select>
            </Field>
            {database && (
              <Field label="SQL extension name" hint="When it differs from the image name: pgvector creates vector.">
                <input className="mono" value={create} onChange={(e) => setCreate(e.target.value)} placeholder={name} spellCheck={false} />
              </Field>
            )}
          </div>
          <p className="muted">Needs {x.requirements}.</p>
          <Submit busy={add.busy} error={add.error} label="Check plan" />
        </form>
      )}
    </section>
  )
}
