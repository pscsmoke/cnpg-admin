import { useEffect, useMemo, useRef, useState } from 'react'
import { api, ApiError, errorText, formatMetric, type ClusterMetrics, type MetricDefinition, type MetricLevel, type MetricPoint, type MetricSource } from './api'
import { LineChart, seriesColor, type ChartSeries } from './Charts'
import { Alert, Empty, Spinner } from './ui'

const REFRESH_MS = 15000
// Windows past an hour need a query backend, and refresh less often.
const WINDOWS = [
  ['15m', 15 * 60e3],
  ['1h', 60 * 60e3],
  ['6h', 6 * 3600e3],
  ['24h', 24 * 3600e3],
  ['7d', 7 * 24 * 3600e3],
] as const
const LIVE_LIMIT = 60 * 60e3

const SOURCE_NAMES: Record<MetricSource['kind'], string> = {
  exporter: "each instance's exporter",
  prometheus: 'Prometheus',
  azure: 'Azure Monitor managed Prometheus',
  aws: 'Amazon Managed Service for Prometheus',
}
// Signals charted per instance; the rest show in the table only.
const CHARTED = ['lag_seconds', 'lag_bytes', 'connections_pct', 'tps', 'wal_ready', 'wal_bytes', 'slot_retained_bytes', 'max_tx_seconds', 'cache_hit_pct', 'temp_bytes_per_sec']

const levelGlyph: Record<string, string> = { ok: '✓', warning: '!', critical: '✖' }

export function LevelBadge({ level, title }: { level: MetricLevel; title?: string }) {
  if (!level) return <span className="muted">–</span>
  return (
    <span className={`badge backup-${level}`} title={title}>
      {levelGlyph[level]} {level}
    </span>
  )
}

// MetricsTab reads the cluster's exporters every 15 seconds and keeps the
// history the server holds (up to an hour while cnpg-admin runs).
export function MetricsTab({ base }: { base: string }) {
  const [data, setData] = useState<{ defs: MetricDefinition[]; snap: ClusterMetrics['snapshot']; source: MetricSource; history: MetricPoint[] }>()
  const [error, setError] = useState<{ text: string; denied: boolean }>()
  const [loading, setLoading] = useState(true)
  const [win, setWin] = useState<number>(WINDOWS[0][1])
  const ranges = data?.source.ranges ?? false
  const last = useRef<string>('')

  useEffect(() => {
    let stop = false
    last.current = ''
    const ranged = ranges && win > 0
    const load = () => {
      setLoading(true)
      // A backend serves the whole window each time; the live exporter's
      // history is in this process, so only newer points are asked for.
      const q = ranged ? `?window=${win / 1000}s` : last.current ? `?since=${encodeURIComponent(last.current)}` : ''
      api<ClusterMetrics>(`${base}/metrics${q}`).then(
        (r) => {
          if (stop) return
          setError(undefined)
          setLoading(false)
          setData((d) => {
            const history = r.source.ranges && ranged ? r.history : [...(d?.history ?? []), ...r.history].slice(-240)
            if (history.length) last.current = history[history.length - 1].at
            return { defs: r.definitions, snap: r.snapshot, source: r.source, history }
          })
        },
        (e) => {
          if (stop) return
          setLoading(false)
          setError({ text: errorText(e), denied: e instanceof ApiError && e.status === 403 })
        },
      )
    }
    if (!ranged) setData((d) => (d ? { ...d, history: [] } : d))
    load()
    const t = window.setInterval(() => document.visibilityState === 'visible' && load(), win > LIVE_LIMIT ? 4 * REFRESH_MS : REFRESH_MS)
    return () => {
      stop = true
      window.clearInterval(t)
    }
  }, [base, win, ranges])

  const pods = useMemo(() => (data ? data.snap.instances.map((i) => i.pod).sort() : []), [data])

  if (error?.denied) {
    return (
      <Alert kind="warn">
        <strong>Metrics need permission to read each instance's exporter.</strong> cnpg-admin reads port 9187 through the API server's pod proxy, which needs{' '}
        <code>get</code> on <code>pods/proxy</code> in this namespace. Ask for that verb, or point cnpg-admin at a Prometheus, Azure Monitor or Amazon
        Managed Prometheus backend with <code>--metrics-url</code> or its settings file.
      </Alert>
    )
  }
  if (!data) {
    return error ? (
      <Alert>{error.text}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading the exporters…
      </Empty>
    )
  }

  const { defs, snap, history } = data
  const now = Date.parse(snap.at)
  const from = now - win
  const byPod = Object.fromEntries(snap.instances.map((i) => [i.pod, i]))
  const shown = defs.filter((d) => snap.instances.some((i) => d.signal in i.values) || (d.rate && history.length < 3))

  return (
    <>
      {error && <Alert>Could not refresh: {error.text}</Alert>}
      <section className="card">
        <div className="card-head">
          <h2>
            Live metrics <LevelBadge level={snap.level} />
          </h2>
          <div className="toolbar">
            <div className="chips" role="group" aria-label="Time window">
              {WINDOWS.filter(([, ms]) => ms <= LIVE_LIMIT || ranges).map(([label, ms]) => (
                <button key={label} type="button" className={`chip ${win === ms ? 'chip-on' : ''}`} aria-pressed={win === ms} onClick={() => setWin(ms)}>
                  {label}
                </button>
              ))}
            </div>
            {loading && <Spinner />}
          </div>
        </div>
        <p className="muted">
          {data.source.kind === 'exporter' ? (
            <>
              Read from each instance's exporter every 15s; history covers the time cnpg-admin has been running, up to an hour. Configure a Prometheus,
              Azure Monitor or Amazon Managed Prometheus backend for longer windows.
            </>
          ) : (
            <>
              Read from {SOURCE_NAMES[data.source.kind]} {data.source.url && <code>{data.source.url}</code>}; history comes from its retention.
            </>
          )}{' '}
          Last reading {new Date(snap.at).toLocaleTimeString()}.
        </p>
        <div className="legend">
          {pods.map((p, i) => (
            <span key={p}>
              <span className="swatch" style={{ background: seriesColor(i) }} /> {p}
              {byPod[p]?.role === 'primary' ? ' (primary)' : ''}
            </span>
          ))}
          <span className="muted">
            <span className="rule rule-warn" /> warning <span className="rule rule-crit" /> critical
          </span>
        </div>
        {snap.findings.length > 0 && (
          <ul className="findings">
            {snap.findings.map((f, i) => (
              <li key={i}>
                <LevelBadge level={f.level} /> <span className="mono">{f.pod}</span> {f.message}
              </li>
            ))}
          </ul>
        )}
      </section>

      <div className="chart-grid">
        {shown
          .filter((d) => CHARTED.includes(d.signal))
          .map((d) => {
            const series: ChartSeries[] = pods
              .map((p, i) => ({
                name: p,
                color: seriesColor(i),
                points: history.map((h) => ({ t: Date.parse(h.at), v: h.instances[p]?.[d.signal] ?? null })),
              }))
              .filter((s) => s.points.some((pt) => pt.v !== null) || d.rate)
            return (
              <section className="card chart-card" key={d.signal}>
                <div className="chart-head">
                  <h3 title={d.help}>{d.title}</h3>
                  <span className="chart-now">{formatMetric(d.unit, snap.values[d.signal])}</span>
                </div>
                <LineChart label={d.title} series={series} unit={d.unit} warn={d.warn} crit={d.crit} from={from} to={now} />
              </section>
            )
          })}
      </div>

      <section className="card">
        <h2>All signals</h2>
        <div className="table-wrap">
          <table className="table compact">
            <thead>
              <tr>
                <th>Signal</th>
                <th>Cluster</th>
                {pods.map((p) => (
                  <th key={p} className="mono">
                    {p}
                    {byPod[p]?.role === 'primary' ? ' (primary)' : ''}
                  </th>
                ))}
                <th>Thresholds</th>
              </tr>
            </thead>
            <tbody>
              {shown.map((d) => (
                <tr key={d.signal}>
                  <td title={d.help}>{d.title}</td>
                  <td>{formatMetric(d.unit, snap.values[d.signal])}</td>
                  {pods.map((p) => {
                    const inst = byPod[p]
                    const lvl = inst?.levels[d.signal]
                    return (
                      <td key={p} className={lvl === 'critical' ? 'bad-text' : lvl === 'warning' ? 'warn-text' : ''}>
                        {inst?.error ? 'unreadable' : formatMetric(d.unit, inst?.values[d.signal])}
                        {lvl === 'warning' || lvl === 'critical' ? ` ${levelGlyph[lvl]}` : ''}
                      </td>
                    )
                  })}
                  <td className="muted">{thresholds(d)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </>
  )
}

function thresholds(d: MetricDefinition): string {
  const cmp = d.below ? '<' : '>'
  const parts: string[] = []
  if (d.warn !== undefined) parts.push(`warn ${cmp} ${formatMetric(d.unit, d.warn)}`)
  if (d.crit !== undefined && d.unit !== 'bool') parts.push(`crit ${cmp} ${formatMetric(d.unit, d.crit)}`)
  if (d.unit === 'bool' && d.crit !== undefined) parts.push(d.below ? 'critical when no' : 'critical when yes')
  return parts.join(', ') || 'trend only'
}
