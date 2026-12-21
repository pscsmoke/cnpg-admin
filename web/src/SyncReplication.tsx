import { useEffect, useState, type FormEvent } from 'react'
import { api, type Access, type Backup, type Plan, type SyncInfo } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { splitList } from './format'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Spinner } from './ui'

// Synchronous replication (spec.postgresql.synchronous), backup retention
// and Backup deletion. As everywhere, the forms only plan: the server builds
// the change, the API server dry-runs it, and the plan dialog asks first.

type DomainSource = 'none' | 'pod' | 'node'

export function SyncReplicationCard({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const info = useLoad(() => api<SyncInfo>(`${base}/sync`), `${base}#${bump}`)
  const s = info.data
  const [on, setOn] = useState(false)
  const [method, setMethod] = useState<'any' | 'first'>('any')
  const [number, setNumber] = useState('1')
  const [durability, setDurability] = useState<'required' | 'preferred'>('required')
  const [quorum, setQuorum] = useState(false)
  const [source, setSource] = useState<DomainSource>('none')
  const [keys, setKeys] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  const reset = () => {
    if (!s) return
    const sy = s.synchronous
    setOn(s.enabled)
    setMethod(sy?.method ?? 'any')
    setNumber(String(sy?.number ?? Math.max(s.maxSyncReplicas ?? 1, 1)))
    setDurability(sy?.dataDurability === 'preferred' || (!sy && (s.minSyncReplicas ?? 0) < (s.maxSyncReplicas ?? 0)) ? 'preferred' : 'required')
    setQuorum(sy?.failoverQuorum ?? false)
    const pod = sy?.podFailureDomainKeys ?? []
    const node = sy?.nodeFailureDomainKeys ?? []
    setSource(pod.length ? 'pod' : node.length ? 'node' : 'none')
    setKeys((pod.length ? pod : node).join(', '))
  }
  useEffect(reset, [s])

  if (!s) {
    return info.error ? (
      <Alert>{info.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading synchronous replication…
      </Empty>
    )
  }
  const denied = access?.editCluster && !access.editCluster.allowed ? access.editCluster : undefined
  const legacy = (s.minSyncReplicas ?? 0) > 0 || (s.maxSyncReplicas ?? 0) > 0
  const standbys = Math.max(s.instances - 1, 0)
  const keyList = splitList(keys)
  const domains = (s.domains ?? []).filter((d) => source !== 'none' && d.source === source)

  const send = (e: FormEvent) => {
    e.preventDefault()
    if (!on) {
      submit(`${base}/sync/plan`, { disable: true })
      return
    }
    const sy = s.synchronous
    const body: Record<string, unknown> = {}
    const n = Number(number)
    if (!sy || n !== sy.number) body.number = n
    if (!sy || method !== sy.method) body.method = method
    const curDur = sy?.dataDurability === 'preferred' ? 'preferred' : 'required'
    if (!sy || durability !== curDur) body.dataDurability = durability
    if (quorum !== (sy?.failoverQuorum ?? false)) body.failoverQuorum = quorum
    const curPod = sy?.podFailureDomainKeys ?? []
    const curNode = sy?.nodeFailureDomainKeys ?? []
    const wantPod = source === 'pod' ? keyList : []
    const wantNode = source === 'node' ? keyList : []
    if (wantPod.join(',') !== curPod.join(',')) body.podFailureDomainKeys = wantPod
    if (wantNode.join(',') !== curNode.join(',')) body.nodeFailureDomainKeys = wantNode
    submit(`${base}/sync/plan`, body)
  }

  const toggleKey = (k: string) => setKeys((keyList.includes(k) ? keyList.filter((x) => x !== k) : [...keyList, k]).join(', '))

  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Synchronous replication</h2>
          <p className="muted">
            <code>spec.postgresql.synchronous</code> · {s.instances} instances ({standbys} standbys). Changes reach PostgreSQL by reload; nothing
            restarts.
          </p>
        </div>
      </div>
      <p>
        <strong>Now:</strong> {s.summary}.
      </p>
      {legacy && (
        <Alert kind="warn">
          This cluster uses the deprecated <code>minSyncReplicas</code> ({s.minSyncReplicas ?? 0}) and <code>maxSyncReplicas</code> ({s.maxSyncReplicas ?? 0}),
          removed in CloudNativePG 1.33. Checking a plan here moves it to <code>spec.postgresql.synchronous</code> in the same patch.
        </Alert>
      )}
      {(s.warnings ?? [])
        .filter((w) => !w.startsWith('minSyncReplicas and maxSyncReplicas'))
        .map((w) => (
          <Alert key={w} kind="warn">
            {w}
          </Alert>
        ))}
      {denied && <Alert kind="warn">You cannot change this cluster: {denied.reason ?? 'Kubernetes RBAC denies patching it'}.</Alert>}
      <form className="form" onSubmit={send}>
        <div className="radio-row">
          <Radio name="sync-on" value="off" current={on ? 'on' : 'off'} onChange={() => setOn(false)}>
            Asynchronous
          </Radio>
          <Radio name="sync-on" value="on" current={on ? 'on' : 'off'} onChange={() => setOn(true)}>
            Synchronous
          </Radio>
        </div>
        {on && (
          <>
            <div className="grid-2">
              <Field label="Standbys each commit waits for" hint={`1 to ${standbys}. Keep it below the number of standbys so one can be down.`}>
                <input type="number" min={1} max={Math.max(standbys, 1)} value={number} onChange={(e) => setNumber(e.target.value)} required />
              </Field>
              <Field label="Method" hint="Quorum (any) waits for the fastest standbys; priority (first) for the first ones listed.">
                <select value={method} onChange={(e) => setMethod(e.target.value as 'any' | 'first')}>
                  <option value="any">any (quorum)</option>
                  <option value="first">first (priority)</option>
                </select>
              </Field>
            </div>
            <Field label="When too few standbys answer">
              <div className="radio-row">
                <Radio name="durability" value="required" current={durability} onChange={setDurability}>
                  Writes stop (required)
                </Radio>
                <Radio name="durability" value="preferred" current={durability} onChange={setDurability}>
                  Writes carry on with fewer (preferred)
                </Radio>
              </div>
            </Field>
            <label className="check">
              <input type="checkbox" checked={quorum} onChange={(e) => setQuorum(e.target.checked)} /> Failover quorum: promote only a replica a quorum
              confirms has every commit
            </label>
            <Field
              label="Failure domains"
              hint="Pick synchronous standbys from other zones or nodes than the primary's. If too few qualify, or an instance lacks the label, CloudNativePG ignores it."
            >
              <div className="radio-row">
                <Radio name="domain" value="none" current={source} onChange={setSource}>
                  None
                </Radio>
                <Radio name="domain" value="pod" current={source} onChange={setSource}>
                  Pod labels
                </Radio>
                <Radio name="domain" value="node" current={source} onChange={setSource}>
                  Node labels
                </Radio>
              </div>
            </Field>
            {source !== 'none' && (
              <Field label={`${source === 'pod' ? 'Pod' : 'Node'} label keys`} hint="Comma-separated, such as topology.kubernetes.io/zone.">
                <input className="mono" value={keys} onChange={(e) => setKeys(e.target.value)} spellCheck={false} />
                {domains.length > 0 && (
                  <table className="table compact">
                    <thead>
                      <tr>
                        <th>Label</th>
                        <th>Per instance</th>
                        <th />
                      </tr>
                    </thead>
                    <tbody>
                      {domains.map((d) => (
                        <tr key={d.key}>
                          <td className="mono">{d.key}</td>
                          <td className="mono small">
                            {Object.entries(d.values)
                              .sort()
                              .map(([n, v]) => `${n}${n === s.primary ? ' (primary)' : ''}=${v}`)
                              .join('  ')}
                            {d.missing?.length ? <div className="error-text">missing on {d.missing.join(', ')}</div> : null}
                          </td>
                          <td className="right">
                            <button type="button" className={`chip ${keyList.includes(d.key) ? 'chip-on' : ''}`} onClick={() => toggleKey(d.key)}>
                              {keyList.includes(d.key) ? 'Using' : 'Use'}
                            </button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </Field>
            )}
          </>
        )}
        <Submit busy={busy} error={error} />
      </form>
    </section>
  )
}

const RETENTION_PRESETS = ['7d', '14d', '30d', '90d']

export function RetentionCard({
  base,
  current,
  objectStore,
  access,
  onPlanned,
}: {
  base: string
  current?: string
  objectStore?: string
  access?: Access
  onPlanned: (p: Plan) => void
}) {
  const now = (current ?? '').split(' ')[0]
  const [policy, setPolicy] = useState(now)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  useEffect(() => setPolicy(now), [now])
  const perm = objectStore ? access?.editObjectStore : access?.editCluster
  const denied = perm && !perm.allowed ? perm : undefined
  const valid = /^[1-9][0-9]*[dwm]$/.test(policy)
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Retention</h2>
          <p className="muted">
            {objectStore ? (
              <>
                Set on ObjectStore <code>{objectStore}</code> (<code>spec.retentionPolicy</code>); every cluster sharing it is affected.
              </>
            ) : (
              <>
                In-core Barman Cloud: <code>spec.backup.retentionPolicy</code> on the cluster (deprecated with in-core Barman Cloud).
              </>
            )}{' '}
            Keeps what is needed to restore to any point in the window; older base backups and WAL are deleted from the object store.
          </p>
        </div>
      </div>
      {denied && <Alert kind="warn">You cannot change it: {denied.reason ?? 'Kubernetes RBAC denies it'}.</Alert>}
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault()
          submit(`${base}/retention/plan`, { policy })
        }}
      >
        <Field label="Recovery window" hint="A number and d (days), w (weeks) or m (months), such as 30d.">
          <input className="mono" value={policy} onChange={(e) => setPolicy(e.target.value.trim())} placeholder="30d" />
          <span className="presets">
            {RETENTION_PRESETS.map((v) => (
              <button type="button" key={v} className={`chip ${policy === v ? 'chip-on' : ''}`} onClick={() => setPolicy(v)}>
                {v}
              </button>
            ))}
          </span>
        </Field>
        {error && <Alert>{error}</Alert>}
        <div className="actions">
          <span className="muted">Nothing changes until you confirm the checked plan.</span>
          {now && (
            <button type="button" className="btn btn-secondary btn-danger" disabled={busy || !!denied} onClick={() => submit(`${base}/retention/plan`, { remove: true })}>
              Remove policy…
            </button>
          )}
          <button type="submit" className="btn btn-primary" disabled={busy || !!denied || !valid || policy === now}>
            {busy ? 'Checking…' : 'Check plan'}
          </button>
        </div>
      </form>
    </section>
  )
}

// planBackupDelete asks the server to plan deleting Backups of the cluster.
export async function planBackupDelete(base: string, body: { names?: string[]; failed?: boolean; olderThanDays?: number }): Promise<Plan> {
  return api<Plan>(`${base}/backups/delete/plan`, { method: 'POST', body })
}

export function failedCount(list: Backup[] | undefined): number {
  return (list ?? []).filter((b) => b.phase === 'failed' || b.phase === 'walArchivingFailing').length
}

export function DeleteBackupsButton({
  base,
  access,
  failed,
  onPlanned,
  onError,
}: {
  base: string
  access?: Access
  failed: number
  onPlanned: (p: Plan) => void
  onError: (e: unknown) => void
}) {
  const [days, setDays] = useState('90')
  return (
    <span className="row-actions">
      {failed > 0 && (
        <ActionButton
          small
          danger
          access={access?.deleteBackup}
          onClick={() => planBackupDelete(base, { failed: true }).then(onPlanned, onError)}
        >
          Delete {failed} failed…
        </ActionButton>
      )}
      <input
        className="mono days-input"
        aria-label="Days"
        type="number"
        min={1}
        value={days}
        onChange={(e) => setDays(e.target.value)}
        title="Delete backups older than this many days (never the newest completed one)"
      />
      <ActionButton
        small
        danger
        access={access?.deleteBackup}
        onClick={() => planBackupDelete(base, { olderThanDays: Number(days) }).then(onPlanned, onError)}
      >
        Delete older than {days}d…
      </ActionButton>
    </span>
  )
}
