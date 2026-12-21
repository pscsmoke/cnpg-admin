import { useEffect, useState, type FormEvent } from 'react'
import { api, type Access, type Plan, type SchedulingInfo } from './api'
import { Submit, usePlanSubmit } from './Forms'
import { splitList } from './format'
import { useLoad } from './hooks'
import { Alert, Empty, Field, Spinner } from './ui'

// Scheduling and topology: pod anti-affinity, node selector, tolerations,
// zone spread, priority class, PodDisruptionBudget and how updates reach
// the primary. Pod template changes roll the instances, so the plan dialog
// asks for the cluster name.

const labelsText = (m?: Record<string, string>) =>
  Object.entries(m ?? {})
    .map(([k, v]) => `${k}=${v}`)
    .join(', ')

function parseLabels(text: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const item of splitList(text)) {
    const i = item.indexOf('=')
    if (i < 0) out[item] = ''
    else out[item.slice(0, i).trim()] = item.slice(i + 1).trim()
  }
  return out
}

export function SchedulingCard({ base, access, bump, onPlanned }: { base: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const info = useLoad(() => api<SchedulingInfo>(`${base}/scheduling`), `${base}#${bump}`)
  const s = info.data
  const [anti, setAnti] = useState('preferred')
  const [topo, setTopo] = useState('')
  const [selector, setSelector] = useState('')
  const [tols, setTols] = useState('')
  const [zone, setZone] = useState('off')
  const [prio, setPrio] = useState('')
  const [pdb, setPdb] = useState(true)
  const [strategy, setStrategy] = useState('unsupervised')
  const [method, setMethod] = useState('restart')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  useEffect(() => {
    if (!s) return
    setAnti(s.antiAffinity)
    setTopo(s.topologyKey)
    setSelector(labelsText(s.nodeSelector))
    setTols((s.tolerations ?? []).join(', '))
    setZone(s.zoneSpread)
    setPrio(s.priorityClassName ?? '')
    setPdb(s.pdb)
    setStrategy(s.primaryUpdateStrategy)
    setMethod(s.primaryUpdateMethod)
  }, [s])
  if (!s) {
    return info.error ? (
      <Alert>{info.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading scheduling…
      </Empty>
    )
  }
  const denied = access?.editCluster && !access.editCluster.allowed ? access.editCluster : undefined
  const send = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = {}
    if (anti !== s.antiAffinity) body.antiAffinity = anti
    if (topo.trim() !== s.topologyKey) body.topologyKey = topo.trim()
    if (selector.trim() !== labelsText(s.nodeSelector)) body.nodeSelector = parseLabels(selector)
    const t = splitList(tols)
    if (t.join(',') !== (s.tolerations ?? []).join(',')) body.tolerations = t
    if (zone !== s.zoneSpread) body.zoneSpread = zone
    if (prio.trim() !== (s.priorityClassName ?? '')) body.priorityClassName = prio.trim()
    if (pdb !== s.pdb) body.pdb = pdb
    if (strategy !== s.primaryUpdateStrategy) body.primaryUpdateStrategy = strategy
    if (method !== s.primaryUpdateMethod) body.primaryUpdateMethod = method
    submit(`${base}/scheduling/plan`, body)
  }
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Scheduling and topology</h2>
          <p className="muted">
            Where the {s.instances} instances run and how updates reach the primary. Changes to placement roll the instances one at a time.
          </p>
        </div>
      </div>
      {(s.placement ?? []).length > 0 && (
        <table className="table compact">
          <thead>
            <tr>
              <th>Instance</th>
              <th>Node</th>
              <th>Zone</th>
            </tr>
          </thead>
          <tbody>
            {s.placement!.map((p) => (
              <tr key={p.instance}>
                <td className="mono">
                  {p.instance}
                  {p.primary ? ' (primary)' : ''}
                </td>
                <td className="mono">{p.node || '–'}</td>
                <td>{p.zone || '–'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {s.matchingNodes >= 0 && (
        <p className="muted">
          {s.matchingNodes} node{s.matchingNodes === 1 ? '' : 's'} match the node selector and tolerations.
        </p>
      )}
      {(s.warnings ?? []).map((w) => (
        <Alert key={w} kind="warn">
          {w}
        </Alert>
      ))}
      {s.hasCustomAffinity && (
        <Alert kind="warn">This cluster has node affinity or extra pod affinity rules set in YAML. They are kept as they are and not shown here.</Alert>
      )}
      {denied && <Alert kind="warn">You cannot change this cluster: {denied.reason ?? 'Kubernetes RBAC denies patching it'}.</Alert>}
      <form className="form" onSubmit={send}>
        <div className="grid-2">
          <Field label="Keep instances apart" hint="Pod anti-affinity between this cluster's instances.">
            <select value={anti} onChange={(e) => setAnti(e.target.value)}>
              <option value="preferred">Preferred (default)</option>
              <option value="required">Required</option>
              <option value="off">Off</option>
            </select>
          </Field>
          <Field label="Apart by" hint="Node label that anti-affinity spreads over.">
            <input className="mono" value={topo} onChange={(e) => setTopo(e.target.value)} spellCheck={false} />
          </Field>
          <Field label="Spread over zones" hint="A topology spread constraint on topology.kubernetes.io/zone.">
            <select value={zone} onChange={(e) => setZone(e.target.value)}>
              <option value="off">Off</option>
              <option value="preferred">Preferred</option>
              <option value="required">Required</option>
            </select>
          </Field>
          <Field label="Priority class">
            <input className="mono" value={prio} onChange={(e) => setPrio(e.target.value)} spellCheck={false} />
          </Field>
          <Field label="Node selector" hint="Comma-separated key=value labels.">
            <input className="mono" value={selector} onChange={(e) => setSelector(e.target.value)} spellCheck={false} />
          </Field>
          <Field label="Tolerations" hint="Comma-separated, such as dedicated=postgres:NoSchedule or gpu:Exists.">
            <input className="mono" value={tols} onChange={(e) => setTols(e.target.value)} spellCheck={false} />
          </Field>
          <Field label="Primary update" hint="Supervised waits for you to switch over or restart the primary.">
            <select value={strategy} onChange={(e) => setStrategy(e.target.value)}>
              <option value="unsupervised">Unsupervised (default)</option>
              <option value="supervised">Supervised</option>
            </select>
          </Field>
          <Field label="Primary update method">
            <select value={method} onChange={(e) => setMethod(e.target.value)}>
              <option value="restart">Restart in place (default)</option>
              <option value="switchover">Switch over to a standby</option>
            </select>
          </Field>
        </div>
        <label className="check">
          <input type="checkbox" checked={pdb} onChange={(e) => setPdb(e.target.checked)} /> PodDisruptionBudget, so node drains wait for the primary to move
        </label>
        <Submit busy={busy} error={error} />
      </form>
    </section>
  )
}
