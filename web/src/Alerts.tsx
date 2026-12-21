import { ApiError, api, type AlertsResponse, type FiringAlert } from './api'
import { ago } from './format'
import { useLoad } from './hooks'
import { Alert, Empty, Spinner } from './ui'

// Alerts from the metrics backend's rule evaluator (the ALERTS series):
// cnpg-admin's rules (cnpg-admin alerts rules) and CNPG's sample rules.

export type AlertsByCluster = Record<string, FiringAlert[]>

export interface FleetAlerts {
  byCluster: AlertsByCluster
  // noBackend lists contexts whose metrics come from the live exporters.
  noBackend: string[]
  errors: Record<string, string>
}

// useFleetAlerts reads the alerts of each context, one request per context.
export function useFleetAlerts(contexts: string[], enabled: boolean, refreshMs: number) {
  const key = enabled ? [...contexts].sort().join(',') : ''
  return useLoad(
    async () => {
      const out: FleetAlerts = { byCluster: {}, noBackend: [], errors: {} }
      if (!enabled) return out
      await Promise.all(
        contexts.map(async (ctx) => {
          try {
            const r = await api<AlertsResponse>(`/api/contexts/${encodeURIComponent(ctx)}/alerts`)
            for (const a of r.alerts) {
              const k = `${ctx}/${a.namespace}/${a.cluster ?? ''}`
              ;(out.byCluster[k] ??= []).push(a)
            }
          } catch (e) {
            if (e instanceof ApiError && e.code === 'noBackend') out.noBackend.push(ctx)
            else out.errors[ctx] = String(e)
          }
        }),
      )
      return out
    },
    key,
    enabled ? refreshMs : 0,
  )
}

export function alertRank(list?: FiringAlert[]): number {
  if (!list?.length) return 3
  if (list.some((a) => a.state === 'firing' && a.severity === 'critical')) return 0
  if (list.some((a) => a.state === 'firing')) return 1
  return 2
}

export function AlertsCell({ list, noBackend, error }: { list?: FiringAlert[]; noBackend?: boolean; error?: string }) {
  if (error) {
    return (
      <span className="text-muted-foreground" title={error}>
        unreadable
      </span>
    )
  }
  if (noBackend) {
    return (
      <span className="text-muted-foreground" title="Alerts need a metrics backend (Prometheus or Amazon Managed Prometheus) for this context">
        –
      </span>
    )
  }
  if (!list?.length) return <span className="text-muted-foreground">none</span>
  const firing = list.filter((a) => a.state === 'firing')
  const crit = firing.filter((a) => a.severity === 'critical').length
  const level = crit > 0 ? 'critical' : firing.length > 0 ? 'warning' : 'ok'
  const text = firing.length > 0 ? `${firing.length} firing` : `${list.length} pending`
  const title = list.map((a) => `${a.state === 'firing' ? '' : '(pending) '}${a.name}: ${a.summary ?? ''}`).join('\n')
  return (
    <span className={`badge backup-${level}`} title={title}>
      {text}
    </span>
  )
}

// AlertsCard lists a cluster's alerts on its Overview tab.
export function AlertsCard({ context, namespace, name }: { context: string; namespace: string; name: string }) {
  const res = useLoad(() => api<AlertsResponse>(`/api/contexts/${encodeURIComponent(context)}/alerts?namespace=${encodeURIComponent(namespace)}`), `${context}/${namespace}`, 30_000)
  if (res.error) {
    if (res.error.includes('metrics backend')) return null
    return <Alert kind="warn">Alerts: {res.error}</Alert>
  }
  if (!res.data) {
    return (
      <Empty>
        <Spinner /> Reading alerts…
      </Empty>
    )
  }
  const mine = res.data.alerts.filter((a) => a.cluster === name)
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Alerts</h2>
          <p className="muted">
            From the metrics backend's alert rules. Write rules for this cluster with <code>cnpg-admin alerts rules {name} -n {namespace} --apply</code>.
          </p>
        </div>
      </div>
      {mine.length === 0 ? (
        <p className="muted">No alerts fire for this cluster.</p>
      ) : (
        <table className="table compact">
          <thead>
            <tr>
              <th>Alert</th>
              <th>Severity</th>
              <th>Since</th>
              <th>Summary</th>
              <th>Look into it</th>
            </tr>
          </thead>
          <tbody>
            {mine.map((a, i) => (
              <tr key={a.name + i}>
                <td className="mono">{a.name}</td>
                <td>
                  <span className={`badge backup-${a.state !== 'firing' ? 'ok' : a.severity === 'critical' ? 'critical' : 'warning'}`}>
                    {a.state === 'firing' ? (a.severity ?? 'firing') : 'pending'}
                  </span>
                </td>
                <td>{a.since ? ago(a.since) : '–'}</td>
                <td>{a.summary ?? Object.entries(a.labels ?? {}).map(([k, v]) => `${k}=${v}`).join(', ')}</td>
                <td className="mono">{a.check ?? '–'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}
