import { useState, type FormEvent } from 'react'
import { api, errorText, type Access, type ImageCatalog, type Plan } from './api'
import { Submit, usePlanSubmit } from './Forms'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Spinner } from './ui'

// Image catalogs (ImageCatalog and ClusterImageCatalog): one image per
// PostgreSQL major. Every cluster on a catalog follows its entry, so one
// change moves them all to a new minor. The forms only plan.

type Editing = { cat: ImageCatalog; major?: number; key?: string } | 'new'

export function CatalogsCard({
  context,
  namespace,
  base,
  cluster,
  access,
  bump,
  onPlanned,
}: {
  context: string
  namespace: string
  base: string
  cluster: string
  access?: Access
  bump: number
  onPlanned: (p: Plan) => void
}) {
  const path = `/api/contexts/${encodeURIComponent(context)}/namespaces/${encodeURIComponent(namespace)}/catalogs`
  const list = useLoad(() => api<{ catalogs: ImageCatalog[]; notes?: string[] }>(path), `${path}#${bump}`)
  const [editing, setEditing] = useState<Editing>()
  const [error, setError] = useState<string>()
  const plan = async (url: string, body: Record<string, unknown>) => {
    setError(undefined)
    try {
      onPlanned(await api<Plan>(url, { method: 'POST', body }))
    } catch (e) {
      setError(errorText(e))
    }
  }
  const v = list.data
  if (!v) {
    return list.error ? (
      <Alert>{list.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading image catalogs…
      </Empty>
    )
  }
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Image catalogs</h2>
          <p className="muted">One image per PostgreSQL major. Every cluster on a catalog follows its entry, so changing it rolls them all to the new image.</p>
        </div>
        <ActionButton access={access?.createCatalog} onClick={() => setEditing('new')}>
          New catalog…
        </ActionButton>
      </div>
      {error && <Alert>{error}</Alert>}
      {(v.notes ?? []).map((n) => (
        <Alert key={n} kind="warn">
          Could not read {n}
        </Alert>
      ))}
      {v.catalogs.length === 0 && <p className="muted">No catalogs in {namespace} and no cluster-wide ones.</p>}
      {v.catalogs.map((cat) => {
        const id = `${cat.kind}/${cat.namespace ?? ''}/${cat.name}`
        const kind = cat.kind === 'ClusterImageCatalog' ? 'cluster' : 'namespaced'
        const edit = cat.kind === 'ClusterImageCatalog' ? access?.editClusterCatalog : access?.editCatalog
        const usesThis = (cat.users ?? []).some((u) => u.kind === 'Cluster' && u.namespace === namespace && u.name === cluster)
        return (
          <div key={id} className="catalog-block">
            <div className="card-head">
              <h3 className="mono">
                {cat.kind} {cat.namespace ? `${cat.namespace}/` : ''}
                {cat.name}
              </h3>
              <div>
                {usesThis ? (
                  <span className="muted">This cluster uses it</span>
                ) : (
                  <ActionButton
                    small
                    access={access?.upgrade}
                    onClick={() =>
                      plan(`${base}/catalog/use/plan`, {
                        catalog: { kind, name: cat.name },
                      })
                    }
                  >
                    Use for {cluster}…
                  </ActionButton>
                )}{' '}
                <ActionButton small access={edit} onClick={() => setEditing({ cat })}>
                  Add major…
                </ActionButton>{' '}
                <ActionButton
                  small
                  danger
                  access={edit}
                  onClick={() =>
                    plan(`${path}/plan`, {
                      action: 'delete',
                      kind,
                      name: cat.name,
                    })
                  }
                >
                  Delete…
                </ActionButton>
              </div>
            </div>
            <table className="table compact">
              <thead>
                <tr>
                  <th>Major</th>
                  <th>Image</th>
                  <th>Used by</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {cat.images.map((im) => (
                  <tr key={im.major}>
                    <td>
                      {im.major}
                      {im.version && <span className="muted"> ({im.version})</span>}
                    </td>
                    <td className="mono small">
                      {im.image}
                      {!im.pinned && <span className="muted"> · not pinned</span>}
                    </td>
                    <td className="small">
                      {(cat.users ?? [])
                        .filter((u) => u.kind === 'Cluster' && u.major === im.major)
                        .map((u) => `${u.namespace}/${u.name}`)
                        .join(', ') || '—'}
                    </td>
                    <td className="right">
                      <ActionButton small access={edit} onClick={() => setEditing({ cat, major: im.major })}>
                        Change…
                      </ActionButton>{' '}
                      <ActionButton
                        small
                        danger
                        access={edit}
                        onClick={() =>
                          plan(`${path}/plan`, {
                            action: 'remove',
                            kind,
                            name: cat.name,
                            major: im.major,
                          })
                        }
                      >
                        Remove…
                      </ActionButton>
                    </td>
                  </tr>
                ))}
                {(cat.components ?? []).map((ci) => (
                  <tr key={ci.key}>
                    <td>{ci.key}</td>
                    <td className="mono small">{ci.image}</td>
                    <td className="small">
                      {(cat.users ?? [])
                        .filter((u) => u.kind === 'Pooler' && u.key === ci.key)
                        .map((u) => `${u.namespace}/${u.name}`)
                        .join(', ') || '—'}
                    </td>
                    <td className="right">
                      <ActionButton small access={edit} onClick={() => setEditing({ cat, key: ci.key })}>
                        Change…
                      </ActionButton>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      })}
      {editing === 'new' && <NewCatalogForm path={path} namespace={namespace} onPlanned={onPlanned} />}
      {editing && editing !== 'new' && (
        <EntryForm key={`${editing.cat.name}/${editing.major}/${editing.key}`} path={path} edit={editing} onPlanned={onPlanned} />
      )}
    </section>
  )
}

function EntryForm({ path, edit, onPlanned }: { path: string; edit: { cat: ImageCatalog; major?: number; key?: string }; onPlanned: (p: Plan) => void }) {
  const cur = edit.key ? edit.cat.components?.find((c) => c.key === edit.key)?.image : edit.cat.images.find((i) => i.major === edit.major)?.image
  const [major, setMajor] = useState(edit.major ? String(edit.major) : '')
  const [image, setImage] = useState(cur ?? '')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const kind = edit.cat.kind === 'ClusterImageCatalog' ? 'cluster' : 'namespaced'
  const send = (e: FormEvent) => {
    e.preventDefault()
    if (edit.key)
      submit(`${path}/plan`, {
        action: 'set-component',
        kind,
        name: edit.cat.name,
        key: edit.key,
        image,
      })
    else
      submit(`${path}/plan`, {
        action: 'set',
        kind,
        name: edit.cat.name,
        major: Number(major),
        image,
      })
  }
  return (
    <form className="form" onSubmit={send}>
      <h3>
        {edit.key ? `Component ${edit.key}` : edit.major ? `PostgreSQL ${edit.major}` : 'Add a major'} in {edit.cat.name}
      </h3>
      {!edit.key && !edit.major && (
        <Field label="Major">
          <input type="number" min={10} value={major} onChange={(e) => setMajor(e.target.value)} required />
        </Field>
      )}
      <Field label="Image" hint="Pin it by digest (image:tag@sha256:…) to roll out exactly what you tested.">
        <input className="mono" value={image} onChange={(e) => setImage(e.target.value)} required spellCheck={false} />
      </Field>
      <Submit busy={busy} error={error} />
    </form>
  )
}

function NewCatalogForm({ path, namespace, onPlanned }: { path: string; namespace: string; onPlanned: (p: Plan) => void }) {
  const [name, setName] = useState('postgresql')
  const [clusterWide, setClusterWide] = useState(false)
  const [lines, setLines] = useState('18=ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie')
  const [parseError, setParseError] = useState<string>()
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const send = (e: FormEvent) => {
    e.preventDefault()
    const images: Record<string, string> = {}
    const components: Record<string, string> = {}
    for (const line of lines.split('\n')) {
      const t = line.trim()
      if (!t) continue
      const i = t.indexOf('=')
      if (i <= 0) {
        setParseError(`"${t}": write MAJOR=IMAGE or KEY=IMAGE`)
        return
      }
      const k = t.slice(0, i).trim()
      if (/^\d+$/.test(k)) images[k] = t.slice(i + 1).trim()
      else components[k] = t.slice(i + 1).trim()
    }
    setParseError(undefined)
    submit(`${path}/plan`, {
      action: 'create',
      kind: clusterWide ? 'cluster' : 'namespaced',
      name,
      images,
      components,
    })
  }
  return (
    <form className="form" onSubmit={send}>
      <h3>New image catalog</h3>
      <div className="grid-2">
        <Field label="Name">
          <input className="mono" value={name} onChange={(e) => setName(e.target.value)} required spellCheck={false} />
        </Field>
        <label className="check">
          <input type="checkbox" checked={clusterWide} onChange={(e) => setClusterWide(e.target.checked)} /> Cluster-wide (ClusterImageCatalog), not only{' '}
          {namespace}
        </label>
      </div>
      <Field label="Images" hint="One per line: MAJOR=IMAGE, or KEY=IMAGE for a component such as pgbouncer=ghcr.io/cloudnative-pg/pgbouncer:1.25.1.">
        <textarea className="mono" rows={4} value={lines} onChange={(e) => setLines(e.target.value)} spellCheck={false} />
      </Field>
      {parseError && <Alert>{parseError}</Alert>}
      <Submit busy={busy} error={error} />
    </form>
  )
}
