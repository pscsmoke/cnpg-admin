import { useMemo, useState } from 'react'
import { ArrowDown, ArrowUp, ArrowUpDown, Columns3, Plus, PlusCircle, RefreshCw, Search, Settings2 } from 'lucide-react'
import { Area, AreaChart, Bar, BarChart, CartesianGrid, Cell, XAxis, YAxis } from 'recharts'
import { api, formatMetric, type ClusterSummary, type Fleet as FleetData, type FleetMetric, type FleetMetrics, type Health } from './api'
import { Sparkline } from './Charts'
import { AlertsCell, alertRank, useFleetAlerts } from './Alerts'
import { LevelBadge } from './Metrics'
import { ago, shortImage, when } from './format'
import { useLoad } from './hooks'
import { href } from './router'
import { Alert, BackupBadge, Empty, HealthBadge, ReplicationBadge, Spinner, SupportBadge } from './ui'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from '@/components/ui/chart'
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Separator } from '@/components/ui/separator'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

const REFRESH_MS = 15000
// CNPG's phase text for a healthy cluster; not worth repeating under Degraded.
const HEALTHY_PHASE = 'Cluster in healthy state'
const HEALTHS: Health[] = ['Healthy', 'Working', 'Degraded', 'Unknown']
const ATTENTION: Health[] = ['Degraded', 'Unknown']

type SortKey = 'context' | 'name' | 'health' | 'instances' | 'lastBackup' | 'backups' | 'check' | 'failover' | 'metrics' | 'alerts' | 'created'

const healthRank: Record<string, number> = { Degraded: 0, Unknown: 1, Working: 2, Healthy: 3 }
const backupRank: Record<string, number> = { critical: 0, warning: 1, ok: 2 }
const backupIssue = (c: ClusterSummary) => !!c.backupHealth && c.backupHealth.level !== 'ok'
const supportRank: Record<string, number> = { critical: 0, warning: 1, unknown: 2, ok: 3 }
const supportIssue = (c: ClusterSummary) => c.support?.level === 'warning' || c.support?.level === 'critical'
const metricRank: Record<string, number> = { critical: 0, warning: 1, ok: 2 }
const LIVE_KEY = 'cnpg-admin.fleetMetrics'
const COLS_KEY = 'cnpg-admin.fleetColumns'

// Columns that can be hidden, with their header text.
const OPTIONAL = {
  context: 'Context',
  primary: 'Primary',
  image: 'Image',
  lastBackup: 'Last backup',
  backups: 'Backups',
  check: 'Version check',
  failover: 'Failover',
  metrics: 'Live metrics',
  alerts: 'Alerts',
  created: 'Age',
} as const
type Col = keyof typeof OPTIONAL

const keyOf = (c: ClusterSummary) => `${c.context}/${c.namespace}/${c.name}`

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
  if (!m) return <span className="text-muted-foreground">–</span>
  if (m.error) {
    return (
      <span className="text-muted-foreground" title={m.error}>
        {m.code === 'forbidden' ? 'no access' : 'unreadable'}
      </span>
    )
  }
  const v = m.values ?? {}
  const top = m.findings?.[0]
  const lag = v.lag_seconds !== undefined ? formatMetric('seconds', v.lag_seconds) : '–'
  return (
    <div className="flex items-center gap-2 whitespace-nowrap">
      <Sparkline values={m.spark?.tps ?? []} width={64} label="Transactions per second, last hour" />
      <LevelBadge level={m.level} title={top ? `${top.pod}: ${top.message}` : 'All signals within thresholds'} />
      <span className="text-muted-foreground text-xs" title="Worst replica lag · connections used · transactions per second">
        lag {lag} · {formatMetric('percent', v.connections_pct)} conns · {formatMetric('per_sec', v.tps)}
      </span>
    </div>
  )
}

// StatCard is one of the section cards above the table; pressing it
// filters the table, pressing it again clears the filter.
function StatCard({
  label,
  value,
  badge,
  footer,
  pressed,
  onClick,
  title,
}: {
  label: string
  value: number
  badge?: React.ReactNode
  footer: React.ReactNode
  pressed: boolean
  onClick: () => void
  title?: string
}) {
  return (
    <button
      type="button"
      aria-pressed={pressed}
      onClick={onClick}
      title={title}
      className={cn(
        'bg-card text-card-foreground focus-visible:ring-ring/50 flex min-w-0 flex-col gap-1.5 rounded-xl border p-4 text-left shadow-xs transition-colors outline-none focus-visible:ring-[3px]',
        pressed ? 'border-primary ring-primary ring-1' : 'hover:bg-accent/60',
      )}
    >
      <span className="flex items-center justify-between gap-2">
        <span className="text-muted-foreground text-sm">{label}</span>
        {badge}
      </span>
      <span className="font-mono text-3xl font-semibold tracking-tight tabular-nums">{value}</span>
      <span className="text-muted-foreground truncate text-xs">{footer}</span>
    </button>
  )
}

// FacetFilter is a dashed button that opens a checklist of values with
// their counts, in the style of the shadcn data-table faceted filter.
function FacetFilter<T extends string>({
  title,
  options,
  selected,
  onChange,
}: {
  title: string
  options: { value: T; count: number }[]
  selected: T[]
  onChange: (v: T[]) => void
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="outline" size="sm" className="h-9 border-dashed">
          <PlusCircle />
          {title}
          {selected.length > 0 && (
            <>
              <Separator orientation="vertical" className="mx-0.5 data-[orientation=vertical]:h-4" />
              {selected.length > 2 ? (
                <Badge variant="muted">{selected.length} selected</Badge>
              ) : (
                selected.map((s) => (
                  <Badge key={s} variant="muted">
                    {s}
                  </Badge>
                ))
              )}
            </>
          )}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-56">
        {options.map((o) => (
          <DropdownMenuCheckboxItem
            key={o.value}
            checked={selected.includes(o.value)}
            onSelect={(e) => e.preventDefault()}
            onCheckedChange={(on) => onChange(on ? [...selected, o.value] : selected.filter((s) => s !== o.value))}
          >
            {o.value}
            <span className="text-muted-foreground ml-auto font-mono text-xs">{o.count}</span>
          </DropdownMenuCheckboxItem>
        ))}
        {selected.length > 0 && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => onChange([])} className="justify-center">
              Clear filter
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// TpsChart stacks the transactions per second of the busiest clusters
// over the samples the server holds (up to the last hour).
function TpsChart({ clusters, metricOf }: { clusters: ClusterSummary[]; metricOf: (c: ClusterSummary) => FleetMetric | undefined }) {
  const top = clusters
    .map((c) => ({ c, m: metricOf(c) }))
    .filter((x) => (x.m?.spark?.tps?.filter((v) => v !== null).length ?? 0) > 1)
    .sort((a, b) => (b.m?.values?.tps ?? 0) - (a.m?.values?.tps ?? 0))
    .slice(0, 3)
  if (top.length === 0) {
    return <Empty>Not enough samples yet. Transactions per second appear here after a minute of live metrics.</Empty>
  }
  const len = Math.max(...top.map((x) => x.m!.spark!.tps.length))
  const data = Array.from({ length: len }, (_, i) => {
    const row: Record<string, number | null> = { i }
    top.forEach((x, s) => {
      const arr = x.m!.spark!.tps
      row[`s${s}`] = arr[i - (len - arr.length)] ?? null
    })
    return row
  })
  const config: ChartConfig = Object.fromEntries(top.map((x, s) => [`s${s}`, { label: x.c.name, color: `var(--chart-${s + 1})` }]))
  return (
    <ChartContainer config={config} className="aspect-auto h-[220px] w-full">
      <AreaChart data={data} margin={{ left: 0, right: 8, top: 8 }}>
        <defs>
          {top.map((_, s) => (
            <linearGradient key={s} id={`fill-s${s}`} x1="0" y1="0" x2="0" y2="1">
              <stop offset="5%" stopColor={`var(--color-s${s})`} stopOpacity={0.3} />
              <stop offset="95%" stopColor={`var(--color-s${s})`} stopOpacity={0.02} />
            </linearGradient>
          ))}
        </defs>
        <CartesianGrid vertical={false} strokeDasharray="3 3" />
        <XAxis dataKey="i" hide />
        <YAxis width={40} tickLine={false} axisLine={false} tickFormatter={(v: number) => formatMetric('count', v)} />
        <ChartTooltip cursor={false} content={<ChartTooltipContent indicator="dot" hideLabel formatter={undefined} />} />
        {top.map((_, s) => (
          <Area
            key={s}
            dataKey={`s${s}`}
            type="monotone"
            fill={`url(#fill-s${s})`}
            stroke={`var(--color-s${s})`}
            strokeWidth={2}
            connectNulls
            isAnimationActive={false}
          />
        ))}
      </AreaChart>
    </ChartContainer>
  )
}

// BackupAgeChart ranks clusters by hours since their last backup and
// colours those whose backup health is not ok.
function BackupAgeChart({ clusters }: { clusters: ClusterSummary[] }) {
  const now = Date.now()
  const never = clusters.filter((c) => !c.lastBackup)
  const data = clusters
    .filter((c) => c.lastBackup)
    .map((c) => ({ name: c.name, hours: Math.round(((now - Date.parse(c.lastBackup!)) / 36e5) * 10) / 10, issue: backupIssue(c) }))
    .sort((a, b) => b.hours - a.hours)
    .slice(0, 6)
  const config: ChartConfig = { hours: { label: 'Hours since backup', color: 'var(--chart-1)' } }
  return (
    <div className="flex flex-col gap-3">
      {data.length > 0 ? (
        <ChartContainer config={config} className="aspect-auto h-[180px] w-full">
          <BarChart data={data} layout="vertical" margin={{ left: 0, right: 16 }}>
            <XAxis type="number" hide />
            <YAxis type="category" dataKey="name" width={130} tickLine={false} axisLine={false} />
            <ChartTooltip cursor={false} content={<ChartTooltipContent hideLabel={false} />} />
            <Bar dataKey="hours" radius={4} isAnimationActive={false}>
              {data.map((d) => (
                <Cell key={d.name} fill={d.issue ? 'var(--chart-4)' : 'var(--color-hours)'} />
              ))}
            </Bar>
          </BarChart>
        </ChartContainer>
      ) : (
        <Empty>No cluster has a completed backup yet.</Empty>
      )}
      {never.length > 0 && (
        <div className="text-muted-foreground flex flex-wrap items-center gap-1.5 border-t pt-3 text-xs">
          <span>Never backed up:</span>
          {never.slice(0, 6).map((c) => (
            <Badge key={keyOf(c)} variant="danger">
              {c.name}
            </Badge>
          ))}
          {never.length > 6 && <span>and {never.length - 6} more</span>}
        </div>
      )}
    </div>
  )
}

export function Fleet({ contexts }: { contexts: string[] }) {
  const [selected, setSelected] = useState<string[]>([])
  const [auto, setAuto] = useState(true)
  const [query, setQuery] = useState('')
  const [healths, setHealths] = useState<Health[]>([])
  // A card filter beyond health: clusters with backup or version/certificate issues.
  const [issues, setIssues] = useState<'' | 'backups' | 'support'>('')
  const [sort, setSort] = useState<{ key: SortKey; desc: boolean }>({ key: 'health', desc: false })
  const [live, setLive] = useState(() => localStorage.getItem(LIVE_KEY) !== 'off')
  const [hidden, setHidden] = useState<Col[]>(() => {
    try {
      return JSON.parse(localStorage.getItem(COLS_KEY) ?? '["image"]')
    } catch {
      return ['image']
    }
  })

  const qs = selected.map((c) => `context=${encodeURIComponent(c)}`).join('&')
  const fleet = useLoad(() => api<FleetData>(`/api/fleet${qs ? '?' + qs : ''}`), qs, auto ? REFRESH_MS : 0)

  const all = useMemo(() => fleet.data?.results.flatMap((r) => r.clusters) ?? [], [fleet.data])
  const failed = fleet.data?.results.filter((r) => r.error) ?? []
  const counts = fleet.data?.counts ?? {}
  const backupIssues = all.filter(backupIssue).length
  const backupCritical = all.filter((c) => c.backupHealth?.level === 'critical').length
  const supportIssues = all.filter(supportIssue).length
  const supportCritical = all.filter((c) => c.support?.level === 'critical').length
  const attention = ATTENTION.reduce((n, h) => n + (counts[h] ?? 0), 0)
  const instances = all.reduce((n, c) => n + c.instances, 0)
  const multi = (fleet.data?.results.length ?? 0) > 1
  const metrics = useFleetMetrics(all, live, auto ? REFRESH_MS : 0)
  const metricOf = (c: ClusterSummary) => metrics.data?.[keyOf(c)]
  const alertContexts = useMemo(() => [...new Set(all.map((c) => c.context))], [all])
  const fleetAlerts = useFleetAlerts(alertContexts, !hidden.includes('alerts'), auto ? REFRESH_MS : 0)
  const alertsOf = (c: ClusterSummary) => fleetAlerts.data?.byCluster[keyOf(c)]
  const shown = (c: Col) => !hidden.includes(c) && (c !== 'context' || multi) && (c !== 'metrics' || live)

  const setCols = (next: Col[]) => {
    setHidden(next)
    localStorage.setItem(COLS_KEY, JSON.stringify(next))
  }

  const rows = useMemo(() => {
    const q = query.trim().toLowerCase()
    const out = all.filter(
      (c) =>
        (healths.length === 0 || healths.includes(c.health)) &&
        (!issues || (issues === 'backups' ? backupIssue(c) : supportIssue(c))) &&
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
        case 'failover':
          return supportRank[c.replication?.level ?? ''] ?? 4
        case 'metrics':
          return metricRank[metricOf(c)?.level ?? ''] ?? 3
        case 'alerts':
          return alertRank(alertsOf(c))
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
      const d = x < y ? -1 : x > y ? 1 : keyOf(a).localeCompare(keyOf(b))
      return sort.desc ? -d : d
    })
  }, [all, query, healths, issues, sort, metrics.data, fleetAlerts.data])

  const same = (a: Health[], b: Health[]) => a.length === b.length && a.every((x) => b.includes(x))
  const pick = (hs: Health[]) => {
    setIssues('')
    setHealths((cur) => (same(cur, hs) ? [] : hs))
  }

  const th = (key: SortKey, label: string) => {
    const on = sort.key === key
    const Icon = on ? (sort.desc ? ArrowDown : ArrowUp) : ArrowUpDown
    return (
      <TableHead aria-sort={on ? (sort.desc ? 'descending' : 'ascending') : 'none'}>
        <button
          type="button"
          className={cn('hover:text-foreground -ml-1 inline-flex items-center gap-1 rounded px-1 py-0.5', on && 'text-foreground')}
          onClick={() => setSort((s) => ({ key, desc: s.key === key ? !s.desc : false }))}
        >
          {label}
          <Icon className={cn('size-3.5', !on && 'opacity-50')} aria-hidden="true" />
        </button>
      </TableHead>
    )
  }

  const n = selected.length || contexts.length
  return (
    <main className="mx-auto flex w-full max-w-[1400px] flex-col gap-5 p-4 md:p-6">
      <div className="flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight">Fleet overview</h1>
          <p className="text-muted-foreground mt-1 text-sm">
            {all.length} cluster{all.length === 1 ? '' : 's'} across {n} context{n === 1 ? '' : 's'}
            {fleet.data && <> · updated {when(fleet.data.at)}</>}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline">
                <Settings2 /> View
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-60">
              <DropdownMenuCheckboxItem checked={auto} onCheckedChange={(v) => setAuto(!!v)} onSelect={(e) => e.preventDefault()}>
                Auto-refresh every 15s
              </DropdownMenuCheckboxItem>
              <DropdownMenuCheckboxItem
                checked={live}
                onSelect={(e) => e.preventDefault()}
                onCheckedChange={(v) => {
                  setLive(!!v)
                  localStorage.setItem(LIVE_KEY, v ? 'on' : 'off')
                }}
              >
                Live metrics (reads each exporter)
              </DropdownMenuCheckboxItem>
            </DropdownMenuContent>
          </DropdownMenu>
          <Button variant="outline" onClick={fleet.reload} disabled={fleet.loading}>
            <RefreshCw className={cn(fleet.loading && 'animate-spin')} /> Refresh
          </Button>
          <Button asChild>
            <a href={href({ page: 'create', context: selected.length === 1 ? selected[0] : undefined })}>
              <Plus /> New cluster
            </a>
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-2 gap-4 md:grid-cols-3 xl:grid-cols-5">
        <StatCard
          label="Clusters"
          value={all.length}
          badge={<Badge variant="muted">{instances} instances</Badge>}
          footer={`${n} context${n === 1 ? '' : 's'}`}
          pressed={healths.length === 0 && !issues}
          onClick={() => {
            setHealths([])
            setIssues('')
          }}
        />
        <StatCard
          label="Healthy"
          value={counts.Healthy ?? 0}
          badge={all.length > 0 && <Badge variant="success">{Math.round(((counts.Healthy ?? 0) / all.length) * 100)}%</Badge>}
          footer={counts.Working ? `${counts.Working} working on a change` : 'No changes in progress'}
          pressed={same(healths, ['Healthy']) && !issues}
          onClick={() => pick(['Healthy'])}
        />
        <StatCard
          label="Needs attention"
          value={attention}
          badge={(counts.Degraded ?? 0) > 0 && <Badge variant="danger">{counts.Degraded} degraded</Badge>}
          footer={attention ? `${counts.Degraded ?? 0} degraded · ${counts.Unknown ?? 0} unknown` : 'Nothing degraded'}
          pressed={same(healths, ATTENTION) && !issues}
          onClick={() => pick(ATTENTION)}
        />
        <StatCard
          label="Backup health"
          value={backupIssues}
          badge={backupCritical > 0 ? <Badge variant="danger">{backupCritical} critical</Badge> : backupIssues > 0 ? <Badge variant="warning">warnings</Badge> : <Badge variant="success">all ok</Badge>}
          footer={backupIssues ? 'Stale, failing or unscheduled backups' : 'Every cluster backed up on schedule'}
          title="Clusters whose backups are stale, failing or not scheduled"
          pressed={issues === 'backups'}
          onClick={() => {
            setHealths([])
            setIssues((v) => (v === 'backups' ? '' : 'backups'))
          }}
        />
        <StatCard
          label="Version check"
          value={supportIssues}
          badge={supportCritical > 0 ? <Badge variant="danger">{supportCritical} critical</Badge> : supportIssues > 0 ? <Badge variant="warning">warnings</Badge> : <Badge variant="success">all ok</Badge>}
          footer={supportIssues ? 'End-of-life, outdated or expiring' : 'Supported versions, valid certificates'}
          title="Clusters on an end-of-life or outdated PostgreSQL or operator, or with certificates about to expire"
          pressed={issues === 'support'}
          onClick={() => {
            setHealths([])
            setIssues((v) => (v === 'support' ? '' : 'support'))
          }}
        />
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

      {all.length > 0 && (
        <div className="grid gap-4 lg:grid-cols-3">
          <Card className="gap-4 lg:col-span-2">
            <CardHeader>
              <CardTitle>Transactions per second</CardTitle>
              <CardDescription>Busiest clusters, primaries, as sampled since the server started (up to an hour)</CardDescription>
            </CardHeader>
            <CardContent>
              {live ? (
                <TpsChart clusters={all} metricOf={metricOf} />
              ) : (
                <Empty>
                  Live metrics are off.{' '}
                  <Button variant="link" className="h-auto p-0" onClick={() => (setLive(true), localStorage.setItem(LIVE_KEY, 'on'))}>
                    Turn them on
                  </Button>
                </Empty>
              )}
            </CardContent>
          </Card>
          <Card className="gap-4">
            <CardHeader>
              <CardTitle>Hours since last backup</CardTitle>
              <CardDescription>Oldest first; amber when backup health is not ok</CardDescription>
            </CardHeader>
            <CardContent>
              <BackupAgeChart clusters={all} />
            </CardContent>
          </Card>
        </div>
      )}

      <section className="flex flex-col gap-3" aria-label="Clusters">
        <div className="flex flex-wrap items-center gap-2">
          <label className="relative">
            <span className="sr-only">Filter clusters</span>
            <Search className="text-muted-foreground pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2" aria-hidden="true" />
            <Input
              type="search"
              placeholder="Filter clusters…"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              className="h-9 w-72 pl-8"
            />
          </label>
          <FacetFilter
            title="Health"
            options={HEALTHS.map((h) => ({ value: h, count: counts[h] ?? 0 }))}
            selected={healths}
            onChange={(v) => {
              setIssues('')
              setHealths(v)
            }}
          />
          {contexts.length > 1 && (
            <FacetFilter
              title="Context"
              options={contexts.map((c) => ({ value: c, count: all.filter((x) => x.context === c).length }))}
              selected={selected}
              onChange={(v) => setSelected([...v].sort())}
            />
          )}
          {(healths.length > 0 || issues || selected.length > 0 || query) && (
            <Button
              variant="ghost"
              size="sm"
              className="h-9"
              onClick={() => {
                setHealths([])
                setIssues('')
                setSelected([])
                setQuery('')
              }}
            >
              Reset
            </Button>
          )}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline" size="sm" className="ml-auto h-9">
                <Columns3 /> Columns
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuLabel>Show columns</DropdownMenuLabel>
              <DropdownMenuSeparator />
              {(Object.keys(OPTIONAL) as Col[]).map((c) => (
                <DropdownMenuCheckboxItem
                  key={c}
                  checked={!hidden.includes(c)}
                  onSelect={(e) => e.preventDefault()}
                  onCheckedChange={(on) => setCols(on ? hidden.filter((h) => h !== c) : [...hidden, c])}
                >
                  {OPTIONAL[c]}
                </DropdownMenuCheckboxItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>

        {!fleet.data && fleet.loading ? (
          <Empty>
            <Spinner /> Reading clusters…
          </Empty>
        ) : rows.length === 0 ? (
          <div className="bg-card rounded-xl border">
            <Empty>{all.length === 0 ? 'No CNPG clusters found in these contexts.' : 'No clusters match the filter.'}</Empty>
          </div>
        ) : (
          <div className="bg-card overflow-hidden rounded-xl border">
            <Table>
              <TableHeader className="bg-muted/60">
                <TableRow>
                  {shown('context') && th('context', 'Context')}
                  {th('name', 'Cluster')}
                  {th('health', 'Health')}
                  {th('instances', 'Ready')}
                  {shown('primary') && <TableHead>Primary</TableHead>}
                  {shown('image') && <TableHead>Image</TableHead>}
                  {shown('lastBackup') && th('lastBackup', 'Last backup')}
                  {shown('backups') && th('backups', 'Backups')}
                  {shown('check') && th('check', 'Check')}
                  {shown('failover') && th('failover', 'Failover')}
                  {shown('metrics') && th('metrics', 'Live metrics')}
                  {shown('alerts') && th('alerts', 'Alerts')}
                  {shown('created') && th('created', 'Age')}
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((c) => {
                  const link = href({ page: 'cluster', context: c.context, namespace: c.namespace, name: c.name, tab: 'overview' })
                  return (
                    <TableRow key={keyOf(c)} className="cursor-pointer" onClick={() => (window.location.hash = link)}>
                      {shown('context') && <TableCell className="text-muted-foreground font-mono text-xs">{c.context}</TableCell>}
                      <TableCell>
                        <a href={link} onClick={(e) => e.stopPropagation()} className="text-foreground font-semibold hover:underline">
                          {c.name}
                        </a>
                        <span className="text-muted-foreground"> / {c.namespace}</span>
                      </TableCell>
                      <TableCell>
                        <HealthBadge health={c.health} />
                        {c.health !== 'Healthy' && c.phase && c.phase !== HEALTHY_PHASE && (
                          <div className="text-muted-foreground mt-0.5 max-w-56 truncate text-xs" title={c.phase}>
                            {c.phase}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className={cn('font-mono text-xs', c.readyInstances < c.instances && 'text-warning font-semibold')}>
                        {c.readyInstances}/{c.instances}
                      </TableCell>
                      {shown('primary') && <TableCell className="font-mono text-xs">{c.primary || '–'}</TableCell>}
                      {shown('image') && (
                        <TableCell className="font-mono text-xs" title={c.image}>
                          {shortImage(c.image)}
                        </TableCell>
                      )}
                      {shown('lastBackup') && (
                        <TableCell title={when(c.lastBackup)}>
                          {c.lastBackup ? ago(c.lastBackup) + ' ago' : <span className="text-muted-foreground">never</span>}
                        </TableCell>
                      )}
                      {shown('backups') && (
                        <TableCell>
                          <BackupBadge health={c.backupHealth} />
                        </TableCell>
                      )}
                      {shown('check') && (
                        <TableCell>
                          <SupportBadge report={c.support} />
                        </TableCell>
                      )}
                      {shown('failover') && (
                        <TableCell>
                          <ReplicationBadge r={c.replication} />
                        </TableCell>
                      )}
                      {shown('metrics') && (
                        <TableCell>
                          <MetricsCell m={metricOf(c)} />
                        </TableCell>
                      )}
                      {shown('alerts') && (
                        <TableCell>
                          <AlertsCell
                            list={alertsOf(c)}
                            noBackend={fleetAlerts.data?.noBackend.includes(c.context)}
                            error={fleetAlerts.data?.errors[c.context]}
                          />
                        </TableCell>
                      )}
                      {shown('created') && <TableCell className="text-muted-foreground">{ago(c.created)}</TableCell>}
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        )}
        {rows.length > 0 && (
          <p className="text-muted-foreground px-1 text-sm">
            {rows.length === all.length ? `${all.length} clusters` : `${rows.length} of ${all.length} clusters shown`}
          </p>
        )}
      </section>
    </main>
  )
}
