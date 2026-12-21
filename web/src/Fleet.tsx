import { useMemo, useState } from 'react'
import { api, formatMetric, type ClusterSummary, type Fleet as FleetData, type FleetMetric, type FleetMetrics, type Health } from './api'
import { Sparkline } from './Charts'
import { LevelBadge } from './Metrics'
import { ago, shortImage, when } from './format'
import { useLoad } from './hooks'
import { href } from './router'
import { Alert, BackupBadge, Empty, HealthBadge, Spinner, SupportBadge } from './ui'

const REFRESH_MS = 15000
// CNPG's phase text for a healthy cluster; not worth repeating under Degraded.
const HEALTHY_PHASE = 'Cluster in healthy state'
const HEALTHS: Health[] = ['Healthy', 'Working', 'Degraded', 'Unknown']

type SortKey = 'context' | 'namespace' | 'name' | 'health' | 'instances' | 'lastBackup' | 'backups' | 'check' | 'metrics' | 'created'

const healthRank: Record<string, number> = { Degraded: 0, Unknown: 1, Working: 2, Healthy: 3 }
const backupRank: Record<string, number> = { critical: 0, warning: 1, ok: 2 }
const backupIssue = (c: ClusterSummary) => !!c.backupHealth && c.backupHealth.level !== 'ok'
const supportRank: Record<string, number> = { critical: 0, warning: 1, unknown: 2, ok: 3 }
const supportIssue = (c: ClusterSummary) => c.support?.level === 'warning' || c.support?.level === 'critical'
const metricRank: Record<string, number> = { critical: 0, warning: 1, ok: 2 }
const LIVE_KEY = 'cnpg-admin.fleetMetrics'

// useFleetMetrics reads the live metrics of every listed cluster, one
// request per context, while enabled.
function useFleetMetrics(clusters: ClusterSummary[], enabled: boolean, refreshMs: number) {
  const byContext = new Map<string, string[]>()
  for (const c of clusters) {
    const list = byContext.get(c.context) ?? []
    list.push(`${c.namespace}/${c.name}`)
    byContext.set(c.context, list)
  }
  const key = enabled ? [...byContext].map(([k, v]) => `${k}:${v.join(',')}`).join(';') : ''
  return useLoad(
    async () => {
      const out: Record<string, FleetMetric> = {}
      if (!enabled) return out
      await Promise.all(
        [...byContext].map(async ([ctx, keys]) => {
          const q = keys.map((k) => `cluster=${encodeURIComponent(k)}`).join('&')
          try {
            const r = await api<FleetMetrics>(`/api/contexts/${encodeURIComponent(ctx)}/metrics?${q}`)
            for (const [k, v] of Object.entries(r.clusters)) out[`${ctx}/${k}`] = v
          } catch (e) {
            for (const k of keys) out[`${ctx}/${k}`] = { level: '', error: String(e) }
          }
        }),
      )
      return out
    },
    key,
    enabled ? refreshMs : 0,
  )
}

function MetricsCell({ m }: { m?: FleetMetric }) {
  if (!m) return <span className="muted">–</span>
  if (m.error) {
    return (
      <span className="muted" title={m.error}>
        {m.code === 'forbidden' ? 'no access' : 'unreadable'}
      </span>
    )
  }
  const v = m.values ?? {}
  const top = m.findings?.[0]
  const lag = v.lag_seconds !== undefined ? formatMetric('seconds', v.lag_seconds) : '–'
  return (
    <div className="metric-cell">
      <LevelBadge level={m.level} title={top ? `${top.pod}: ${top.message}` : 'All signals within thresholds'} />
      <span className="sub" title="Worst replica lag · connections used · transactions per second">
        lag {lag} · {formatMetric('percent', v.connections_pct)} conns · {formatMetric('per_sec', v.tps)}
      </span>
      <Sparkline values={m.spark?.tps ?? []} label="Transactions per second, last hour" />
    </div>
  )
}

export function Fleet({ contexts }: { contexts: string[] }) {
  const [selected, setSelected] = useState<string[]>([])
  const [auto, setAuto] = useState(true)
  const [query, setQuery] = useState('')
  const [health, setHealth] = useState<Health | 'backups' | 'support' | ''>('')
  const [sort, setSort] = useState<{ key: SortKey; desc: boolean }>({ key: 'health', desc: false })
  const [live, setLive] = useState(() => localStorage.getItem(LIVE_KEY) !== 'off')

  const qs = selected.map((c) => `context=${encodeURIComponent(c)}`).join('&')
  const fleet = useLoad(() => api<FleetData>(`/api/fleet${qs ? '?' + qs : ''}`), qs, auto ? REFRESH_MS : 0)

  const all = useMemo(() => fleet.data?.results.flatMap((r) => r.clusters) ?? [], [fleet.data])
  const failed = fleet.data?.results.filter((r) => r.error) ?? []
  const backupIssues = all.filter(backupIssue).length
  const backupCritical = all.filter((c) => c.backupHealth?.level === 'critical').length
  const supportIssues = all.filter(supportIssue).length
  const supportCritical = all.filter((c) => c.support?.level === 'critical').length
  const multi = (fleet.data?.results.length ?? 0) > 1
  const metrics = useFleetMetrics(all, live, auto ? REFRESH_MS : 0)
  const metricOf = (c: ClusterSummary) => metrics.data?.[`${c.context}/${c.namespace}/${c.name}`]

  const rows = useMemo(() => {
    const q = query.trim().toLowerCase()
    const out = all.filter(
      (c) =>
        (!health || c.health === health || (health === 'backups' && backupIssue(c)) || (health === 'support' && supportIssue(c))) &&
        (!q || [c.context, c.namespace, c.name, c.primary, c.image, c.phase].some((v) => v.toLowerCase().includes(q))),
    )
    const val = (c: ClusterSummary): string | number => {
      switch (sort.key) {
        case 'health':
          return (healthRank[c.health] ?? 9) * 10 + (backupRank[c.backupHealth?.level ?? ''] ?? 3)
        case 'backups':
          return backupRank[c.backupHealth?.level ?? ''] ?? 3
        case 'check':
          return supportRank[c.support?.level ?? ''] ?? 4
        case 'metrics':
          return metricRank[metricOf(c)?.level ?? ''] ?? 3
        case 'instances':
          return c.readyInstances - c.instances
        case 'lastBackup':
          return c.lastBackup ? Date.parse(c.lastBackup) : 0
        case 'created':
          return Date.parse(c.created)
        default:
          return c[sort.key]
      }
    }
    return out.sort((a, b) => {
      const x = val(a)
      const y = val(b)
      const d = x < y ? -1 : x > y ? 1 : `${a.context}/${a.namespace}/${a.name}`.localeCompare(`${b.context}/${b.namespace}/${b.name}`)
      return sort.desc ? -d : d
    })
  }, [all, query, health, sort, metrics.data])

  const toggleContext = (c: string) =>
    setSelected((s) => (s.includes(c) ? s.filter((x) => x !== c) : [...s, c].sort()))

  const th = (key: SortKey, label: string) => (
    <th aria-sort={sort.key === key ? (sort.desc ? 'descending' : 'ascending') : 'none'}>
      <button type="button" className="th-sort" onClick={() => setSort((s) => ({ key, desc: s.key === key ? !s.desc : false }))}>
        {label}
        {sort.key === key ? (sort.desc ? ' ↓' : ' ↑') : ''}
      </button>
    </th>
  )

  return (
    <main className="page">
      <div className="page-head">
        <div>
          <h1>Fleet</h1>
          <p className="muted">
            Every CloudNativePG cluster in {selected.length || contexts.length} context
            {(selected.length || contexts.length) === 1 ? '' : 's'}.
            {fleet.data && <> Updated {when(fleet.data.at)}.</>}
          </p>
        </div>
        <div className="toolbar">
          <label className="check">
            <input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> Auto-refresh
          </label>
          <label className="check" title="Read every cluster's metrics exporter through the pod proxy">
            <input
              type="checkbox"
              checked={live}
              onChange={(e) => {
                setLive(e.target.checked)
                localStorage.setItem(LIVE_KEY, e.target.checked ? 'on' : 'off')
              }}
            />{' '}
            Live metrics
          </label>
          <button type="button" className="btn btn-secondary" onClick={fleet.reload} disabled={fleet.loading}>
            {fleet.loading ? <Spinner /> : 'Refresh'}
          </button>
          <a className="btn btn-primary" href={href({ page: 'create', context: selected.length === 1 ? selected[0] : undefined })}>
            New cluster
          </a>
        </div>
      </div>

      {contexts.length > 1 && (
        <div className="chips" role="group" aria-label="Contexts">
          <button type="button" className={`chip ${selected.length === 0 ? 'chip-on' : ''}`} onClick={() => setSelected([])}>
            All contexts
          </button>
          {contexts.map((c) => (
            <button
              type="button"
              key={c}
              className={`chip ${selected.includes(c) ? 'chip-on' : ''}`}
              onClick={() => toggleContext(c)}
              aria-pressed={selected.includes(c)}
            >
              {c}
            </button>
          ))}
        </div>
      )}

      <div className="tiles">
        <button type="button" className={`tile ${health === '' ? 'tile-on' : ''}`} onClick={() => setHealth('')}>
          <span className="tile-n">{all.length}</span>
          <span className="tile-l">Clusters</span>
        </button>
        {HEALTHS.map((h) => (
          <button
            type="button"
            key={h}
            className={`tile tile-${h.toLowerCase()} ${health === h ? 'tile-on' : ''}`}
            onClick={() => setHealth(health === h ? '' : h)}
          >
            <span className="tile-n">{fleet.data?.counts[h] ?? 0}</span>
            <span className="tile-l">{h}</span>
          </button>
        ))}
        {backupIssues > 0 && (
          <button
            type="button"
            className={`tile tile-backup ${health === 'backups' ? 'tile-on' : ''}`}
            onClick={() => setHealth(health === 'backups' ? '' : 'backups')}
            title="Clusters whose backups are stale, failing or not scheduled"
          >
            <span className="tile-n">{backupIssues}</span>
            <span className="tile-l">Backup warnings{backupCritical > 0 ? ` (${backupCritical} critical)` : ''}</span>
          </button>
        )}
        {supportIssues > 0 && (
          <button
            type="button"
            className={`tile tile-backup ${health === 'support' ? 'tile-on' : ''}`}
            onClick={() => setHealth(health === 'support' ? '' : 'support')}
            title="Clusters on an end-of-life or outdated PostgreSQL or operator, or with certificates about to expire"
          >
            <span className="tile-n">{supportIssues}</span>
            <span className="tile-l">Version or certificate warnings{supportCritical > 0 ? ` (${supportCritical} critical)` : ''}</span>
          </button>
        )}
      </div>

      {fleet.error && <Alert>Could not refresh: {fleet.error}</Alert>}
      {failed.length > 0 && (
        <Alert kind="warn">
          <strong>
            {failed.length} context{failed.length === 1 ? '' : 's'} could not be read.
          </strong>{' '}
          The clusters of the others are shown.
          <ul className="plain">
            {failed.map((f) => (
              <li key={f.context}>
                <code>{f.context}</code>: {f.error?.replace(`context "${f.context}": `, '')}
              </li>
            ))}
          </ul>
        </Alert>
      )}

      <div className="filter">
        <input
          type="search"
          placeholder="Filter by name, namespace, context, primary or image"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          aria-label="Filter clusters"
        />
      </div>

      {!fleet.data && fleet.loading ? (
        <Empty>
          <Spinner /> Reading clusters…
        </Empty>
      ) : rows.length === 0 ? (
        <Empty>{all.length === 0 ? 'No CNPG clusters found in these contexts.' : 'No clusters match the filter.'}</Empty>
      ) : (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                {multi && th('context', 'Context')}
                {th('namespace', 'Namespace')}
                {th('name', 'Cluster')}
                {th('health', 'Health')}
                {th('instances', 'Ready')}
                <th>Primary</th>
                <th>Image</th>
                {th('lastBackup', 'Last backup')}
                {th('backups', 'Backups')}
                {th('check', 'Check')}
                {live && th('metrics', 'Metrics')}
                {th('created', 'Age')}
              </tr>
            </thead>
            <tbody>
              {rows.map((c) => {
                const link = href({ page: 'cluster', context: c.context, namespace: c.namespace, name: c.name, tab: 'overview' })
                return (
                  <tr key={`${c.context}/${c.namespace}/${c.name}`} className="row-link" onClick={() => (window.location.hash = link)}>
                    {multi && <td className="muted">{c.context}</td>}
                    <td>{c.namespace}</td>
                    <td>
                      <a href={link} onClick={(e) => e.stopPropagation()}>
                        <strong>{c.name}</strong>
                      </a>
                    </td>
                    <td>
                      <HealthBadge health={c.health} />
                      {c.health !== 'Healthy' && c.phase && c.phase !== HEALTHY_PHASE && <div className="sub">{c.phase}</div>}
                    </td>
                    <td className={c.readyInstances < c.instances ? 'warn-text' : ''}>
                      {c.readyInstances}/{c.instances}
                    </td>
                    <td className="mono">{c.primary || '–'}</td>
                    <td className="mono" title={c.image}>
                      {shortImage(c.image)}
                    </td>
                    <td title={when(c.lastBackup)}>{c.lastBackup ? ago(c.lastBackup) + ' ago' : <span className="muted">never</span>}</td>
                    <td>
                      <BackupBadge health={c.backupHealth} />
                    </td>
                    <td>
                      <SupportBadge report={c.support} />
                    </td>
                    {live && (
                      <td>
                        <MetricsCell m={metricOf(c)} />
                      </td>
                    )}
                    <td>{ago(c.created)}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </main>
  )
}
