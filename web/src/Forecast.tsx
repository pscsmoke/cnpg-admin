import { useState } from 'react'
import { api, type Forecast, type MetricLevel } from './api'
import { useLoad } from './hooks'
import { LevelBadge } from './Metrics'
import { bytes } from './Replication'
import { Alert, Empty, Field, Spinner } from './ui'

// Capacity forecast: a straight line through each volume's use over the
// window, from the metrics backend's history, and when it reaches 100%.

const WINDOWS: [string, string][] = [
  ['24h', 'Last day'],
  ['168h', 'Last 7 days'],
  ['336h', 'Last 14 days'],
  ['744h', 'Last 31 days'],
]

const signed = (v: number, f: (n: number) => string) => (v < 0 ? `−${f(-v)}` : `+${f(v)}`)

export function ForecastCard({ base }: { base: string }) {
  const [window, setWindow] = useState('168h')
  const res = useLoad(() => api<Forecast>(`${base}/forecast?window=${window}`), `${base}#${window}`)
  const f = res.data
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Capacity forecast</h2>
          <p className="muted">How fast each volume fills, from the metrics backend's history. Under 14 days is critical, under 30 a warning.</p>
        </div>
      </div>
      <Field label="History">
        <select value={window} onChange={(e) => setWindow(e.target.value)}>
          {WINDOWS.map(([v, l]) => (
            <option key={v} value={v}>
              {l}
            </option>
          ))}
        </select>
      </Field>
      {res.error && <Alert kind="warn">{res.error}</Alert>}
      {!f && !res.error && (
        <Empty>
          <Spinner /> Reading history…
        </Empty>
      )}
      {f && (
        <>
          <table className="table compact">
            <thead>
              <tr>
                <th>Instance</th>
                <th>Used</th>
                <th>Per day</th>
                <th>In 30 days</th>
                <th>Full in</th>
                <th>Level</th>
              </tr>
            </thead>
            <tbody>
              {f.volumes.map((v) => (
                <tr key={v.pod}>
                  <td className="mono">{v.pod}</td>
                  <td>{v.usedPct.now.toFixed(1)}%</td>
                  <td>{signed(v.usedPct.perDay, (n) => `${n.toFixed(2)}%`)}</td>
                  <td>{Math.min(v.usedPct.in30Days, 100).toFixed(1)}%</td>
                  <td>
                    {v.daysUntilFull === undefined
                      ? 'not growing'
                      : `${Math.round(v.daysUntilFull)} days${v.fullAt ? ` (${new Date(v.fullAt).toLocaleDateString()})` : ''}`}
                  </td>
                  <td>
                    <LevelBadge level={v.level as MetricLevel} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {f.database && (
            <p>
              <strong>Databases:</strong> {bytes(f.database.now)}, {signed(f.database.perDay, bytes)} a day; {bytes(f.database.in30Days)} in 30 days and{' '}
              {bytes(f.database.in90Days)} in 90.
            </p>
          )}
          {f.wal && (
            <p>
              <strong>WAL on disk:</strong> {bytes(f.wal.now)}, {signed(f.wal.perDay, bytes)} a day.
            </p>
          )}
          {(f.notes ?? []).map((n) => (
            <p key={n} className="muted">
              {n}
            </p>
          ))}
        </>
      )}
    </section>
  )
}
