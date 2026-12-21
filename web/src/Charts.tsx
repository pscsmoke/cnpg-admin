import { useEffect, useRef, useState } from 'react'
import { formatMetric, type MetricUnit } from './api'

// Series colours: the validated categorical order, assigned by instance in
// sorted order so an instance keeps its colour across charts and reloads.
// Light and dark steps live in styles.css as --series-N.
export const SERIES = 8
export const seriesColor = (i: number) => `var(--series-${(i % SERIES) + 1})`

export interface ChartSeries {
  name: string
  color: string
  points: { t: number; v: number | null }[]
}

function useWidth<T extends HTMLElement>(): [React.RefObject<T | null>, number] {
  const ref = useRef<T>(null)
  const [w, setW] = useState(0)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const ro = new ResizeObserver(() => setW(el.clientWidth))
    ro.observe(el)
    setW(el.clientWidth)
    return () => ro.disconnect()
  }, [])
  return [ref, w]
}

// niceMax rounds a maximum up to 2, 4, 6, 8 or 10 times a power of ten,
// so the middle tick is a round number too.
function niceMax(v: number): number {
  if (v <= 0) return 2
  const p = Math.pow(10, Math.floor(Math.log10(v)))
  for (const m of [1, 2, 4, 6, 8, 10]) if (v <= m * p && (m * p) / 2 >= 1) return m * p
  return 10 * p
}

// clock labels a time: hours and minutes, with the day for windows past a day.
const clock = (t: number, span: number) =>
  span > 24 * 3600e3
    ? new Date(t).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
    : new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })

// LineChart draws one line per series over a shared time axis, with the
// warning and critical thresholds as dashed rules and a hover crosshair.
export function LineChart({
  series,
  unit,
  warn,
  crit,
  from,
  to,
  height = 140,
  label,
}: {
  series: ChartSeries[]
  unit: MetricUnit
  warn?: number
  crit?: number
  from: number
  to: number
  height?: number
  label: string
}) {
  const [ref, width] = useWidth<HTMLDivElement>()
  const [hover, setHover] = useState<number>()
  const pad = { l: 56, r: 10, t: 8, b: 20 }
  const w = Math.max(0, width - pad.l - pad.r)
  const h = height - pad.t - pad.b
  let max = 0
  for (const s of series) for (const p of s.points) if (p.v !== null && p.v > max) max = p.v
  if (unit === 'percent') max = Math.max(max, 100)
  else if (unit === 'bool') max = 1
  else {
    // Show a threshold only when the data comes within reach of it.
    for (const t of [warn, crit]) if (t !== undefined && t > 0 && t <= max * 1.5) max = Math.max(max, t)
    max = niceMax(max * 1.1)
  }
  const x = (t: number) => pad.l + (to > from ? ((t - from) / (to - from)) * w : 0)
  const y = (v: number) => pad.t + h - (v / max) * h
  const ticks = unit === 'bool' ? [0, 1] : [0, max / 2, max]
  const times = series[0]?.points.map((p) => p.t) ?? []

  const path = (s: ChartSeries) => {
    let d = ''
    let pen = false
    for (const p of s.points) {
      if (p.v === null || p.t < from) {
        pen = false
        continue
      }
      d += `${pen ? 'L' : 'M'}${x(p.t).toFixed(1)},${y(p.v).toFixed(1)}`
      pen = true
    }
    return d
  }

  const onMove = (e: React.PointerEvent<SVGSVGElement>) => {
    const r = e.currentTarget.getBoundingClientRect()
    const px = e.clientX - r.left
    let best: number | undefined
    let dist = Infinity
    times.forEach((t, i) => {
      const d = Math.abs(x(t) - px)
      if (t >= from && d < dist) {
        dist = d
        best = i
      }
    })
    setHover(best)
  }

  const visible = times.some((t) => t >= from)
  return (
    <div className="chart" ref={ref}>
      {width > 0 && (
        <svg width={width} height={height} role="img" aria-label={label} onPointerMove={onMove} onPointerLeave={() => setHover(undefined)}>
          {ticks.map((v) => (
            <g key={v}>
              <line className="chart-gridline" x1={pad.l} x2={pad.l + w} y1={y(v)} y2={y(v)} />
              <text className="chart-axis" x={pad.l - 6} y={y(v) + 4} textAnchor="end">
                {formatMetric(unit, v)}
              </text>
            </g>
          ))}
          {[from, (from + to) / 2, to].map((t, i) => (
            <text key={i} className="chart-axis" x={x(t)} y={height - 4} textAnchor={i === 0 ? 'start' : i === 2 ? 'end' : 'middle'}>
              {clock(t, to - from)}
            </text>
          ))}
          {warn !== undefined && warn <= max && warn > 0 && <line className="chart-warn" x1={pad.l} x2={pad.l + w} y1={y(warn)} y2={y(warn)} />}
          {crit !== undefined && crit <= max && crit > 0 && unit !== 'bool' && (
            <line className="chart-crit" x1={pad.l} x2={pad.l + w} y1={y(crit)} y2={y(crit)} />
          )}
          {series.map((s) => (
            <path key={s.name} d={path(s)} fill="none" stroke={s.color} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
          ))}
          {series.map((s) => {
            const last = [...s.points].reverse().find((p) => p.v !== null && p.t >= from)
            return last && last.v !== null ? <circle key={s.name} cx={x(last.t)} cy={y(last.v)} r={3} fill={s.color} /> : null
          })}
          {hover !== undefined && (
            <>
              <line className="chart-cross" x1={x(times[hover])} x2={x(times[hover])} y1={pad.t} y2={pad.t + h} />
              {series.map((s) => {
                const p = s.points[hover]
                return p && p.v !== null ? (
                  <circle key={s.name} cx={x(p.t)} cy={y(p.v)} r={4} fill={s.color} stroke="var(--surface)" strokeWidth={2} />
                ) : null
              })}
            </>
          )}
          {!visible && (
            <text className="chart-axis" x={pad.l + w / 2} y={pad.t + h / 2} textAnchor="middle">
              Collecting… (rates need two readings 30s apart)
            </text>
          )}
          {/* A wide transparent target makes hovering easy. */}
          <rect x={pad.l} y={pad.t} width={w} height={h} fill="transparent" />
        </svg>
      )}
      {hover !== undefined && (
        <div className="chart-tip" style={{ left: Math.min(x(times[hover]) + 8, Math.max(0, width - 180)) }}>
          <div className="muted">{new Date(times[hover]).toLocaleTimeString()}</div>
          {series.map((s) => (
            <div key={s.name}>
              <span className="swatch" style={{ background: s.color }} /> {s.name}: <strong>{formatMetric(unit, s.points[hover]?.v)}</strong>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

// Sparkline is a small trend line without axes, for table cells.
export function Sparkline({ values, width = 80, height = 20, label }: { values: (number | null)[]; width?: number; height?: number; label: string }) {
  const nums = values.filter((v): v is number => v !== null)
  if (nums.length < 2) return <svg width={width} height={height} aria-hidden="true" />
  const max = Math.max(...nums)
  const min = Math.min(...nums)
  const span = max - min || 1
  let d = ''
  let pen = false
  values.forEach((v, i) => {
    if (v === null) {
      pen = false
      return
    }
    const px = (i / (values.length - 1)) * (width - 4) + 2
    const py = height - 2 - ((v - min) / span) * (height - 4)
    d += `${pen ? 'L' : 'M'}${px.toFixed(1)},${py.toFixed(1)}`
    pen = true
  })
  return (
    <svg width={width} height={height} role="img" aria-label={label} className="spark">
      <path d={d} fill="none" stroke="var(--series-1)" strokeWidth={1.5} strokeLinejoin="round" strokeLinecap="round" />
    </svg>
  )
}
