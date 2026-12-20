// Types mirror the Go API in internal/web and internal/core.

export type Health = 'Healthy' | 'Degraded' | 'Working' | 'Unknown'

export interface ClusterSummary {
  context: string
  namespace: string
  name: string
  health: Health
  phase: string
  instances: number
  readyInstances: number
  primary: string
  image: string
  lastBackup?: string
  created: string
  backupHealth?: BackupHealth
}

export type BackupLevel = 'ok' | 'warning' | 'critical'

export interface BackupMethod {
  method: string
  plugin?: string
}

export interface Schedule {
  namespace: string
  name: string
  cluster: string
  schedule: string
  method: string
  plugin?: string
  target?: string
  online?: boolean
  immediate: boolean
  suspended: boolean
  backupOwnerReference: string
  lastSchedule?: string
  nextSchedule?: string
  error?: string
  intervalSeconds: number
}

export interface BackupHealth {
  level: BackupLevel
  methods: BackupMethod[]
  lastSuccessful?: string
  lastSuccessfulName?: string
  lastFailed?: string
  lastFailedName?: string
  lastFailedError?: string
  running?: string
  firstRecoverability?: string
  wal: { state: 'ok' | 'failing' | 'starting' | 'off'; message?: string; since?: string }
  retention?: string
  objectStore?: { name: string; serverName: string; retention?: string; error?: string }
  schedules: Schedule[]
  activeSchedules: number
  nextRun?: string
  maxAgeSeconds: number
  issues: { level: BackupLevel; text: string }[]
}

export function methodText(m: { method: string; plugin?: string }): string {
  return m.plugin ? `${m.method} (${m.plugin})` : m.method
}

// headline is the most important finding, as in the Go Health.Headline.
export function headline(h: BackupHealth): string {
  for (const l of ['critical', 'warning'] as const) {
    const i = h.issues.find((x) => x.level === l)
    if (i) return i.text
  }
  return 'Backups look healthy'
}

export interface FleetResult {
  context: string
  clusters: ClusterSummary[]
  error?: string
  tookMs: number
}

export interface Fleet {
  at: string
  results: FleetResult[]
  counts: Partial<Record<Health, number>>
}

export interface Instance {
  name: string
  role: string
  status: string
  timeline?: number
  ip?: string
  fenced?: boolean
}

export interface Topology {
  replica: boolean
  distributed: boolean
  self?: string
  primary?: string
  source?: string
  demotionToken?: string
  externalClusters?: string[]
}

export interface Condition {
  type: string
  status: string
  reason?: string
  message?: string
  changed: string
}

export interface KubeEvent {
  type: string
  reason: string
  object: string
  message: string
  count: number
  last: string
}

export interface ClusterDetail extends ClusterSummary {
  phaseReason?: string
  targetPrimary?: string
  timeline?: number
  instanceList: Instance[]
  conditions: Condition[]
  storageSize?: string
  storageClass?: string
  walStorageSize?: string
  backup: string
  firstRecoverability?: string
  lastFailedBackup?: string
  services: { rw: string; ro: string; r: string }
  appSecret?: string
  replicaCluster: boolean
  topology: Topology
  hibernation?: string
  hibernated: boolean
  fenced: string[]
  fencedError?: string
  events: KubeEvent[]
  eventsError?: string
  backupHealth?: BackupHealth
}

export interface Backup {
  namespace: string
  name: string
  cluster: string
  method: string
  plugin?: string
  phase: string
  backupID?: string
  started?: string
  stopped?: string
  error?: string
}

export interface Database {
  namespace: string
  resource: string
  cluster: string
  name: string
  owner: string
  ensure: string
  reclaimPolicy: string
  status: string
  message?: string
  extensions?: string[]
  schemas?: string[]
  created: string
}

export interface Role {
  namespace: string
  cluster: string
  name: string
  via: string
  resource?: string
  attributes: string[]
  inRoles?: string[]
  connectionLimit: number
  validUntil?: string
  password: string
  ensure: string
  status: string
  message?: string
}

export interface AccessResult {
  allowed: boolean
  reason?: string
}

export type Access = Record<string, AccessResult>

export interface PlanStep {
  verb: string
  kind: string
  namespace: string
  name: string
  why: string
}

export interface Plan {
  id: string
  context: string
  kind: string
  title: string
  details: { label: string; value: string }[]
  steps: PlanStep[]
  warnings: string[]
  destructive: boolean
  confirm?: string
  manifest?: string
  expiresAt: string
  done: string
}

export interface Session {
  version: string
  contexts: string[]
  planTTL: number
}

export class ApiError extends Error {
  status: number
  code?: string
  constructor(status: number, message: string, code?: string) {
    super(message)
    this.status = status
    this.code = code
  }
}

export async function api<T>(path: string, init?: { method?: string; body?: unknown }): Promise<T> {
  const method = init?.method ?? 'GET'
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (method !== 'GET') {
    // Required on every change; see internal/web/auth.go.
    headers['X-CNPG-Admin'] = '1'
  }
  let body: string | undefined
  if (init?.body !== undefined) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(init.body)
  }
  const res = await fetch(path, { method, headers, body, credentials: 'same-origin' })
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let data: unknown = undefined
  try {
    data = text ? JSON.parse(text) : undefined
  } catch {
    // not JSON
  }
  if (!res.ok) {
    const e = data as { error?: string; code?: string } | undefined
    throw new ApiError(res.status, e?.error ?? (text || res.statusText), e?.code)
  }
  return data as T
}

const enc = encodeURIComponent

export function clusterPath(ctx: string, ns: string, name: string): string {
  return `/api/clusters/${enc(ctx)}/${enc(ns)}/${enc(name)}`
}

export function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

export interface LogLine {
  time?: string
  level?: string
  logger?: string
  message: string
  raw: string
}

export interface LogResult {
  pod: string
  instances: string[]
  lines: LogLine[]
  at: string
}

export interface Credentials {
  user: 'app' | 'superuser'
  secret: string
  username: string
  password: string
  host: string
  port: string
  dbname?: string
  uri?: string
  jdbcURI?: string
  revealed: boolean
}

export interface Pooler {
  context?: string
  namespace: string
  name: string
  cluster: string
  type: 'rw' | 'ro' | 'r'
  instances: number
  ready: number
  poolMode: 'session' | 'transaction'
  paused: boolean
  phase?: string
  phaseReason?: string
  error?: string
  image?: string
  parameters?: Record<string, string>
  pgHBA?: string[]
  customAuth: boolean
  service: string
  created: string
}

export function poolerState(p: Pooler): string {
  if (p.error || p.phase === 'failed') return 'failed'
  if (p.paused) return 'paused'
  if (p.phase === 'inactive') return 'inactive'
  if (p.ready < p.instances) return 'starting'
  return 'active'
}

export interface ImageRef {
  image: string
  repository: string
  tag?: string
  digest?: string
  major: number
  minor: number
  suffix?: string
  distro?: string
  flavor?: string
}

export function imageVersion(r: ImageRef): string {
  if (!r.major) return 'unknown'
  return r.minor < 0 ? String(r.major) : `${r.major}.${r.minor}`
}

export interface VersionInfo {
  image: ImageRef
  running?: string
  catalog?: string
  catalogKind?: string
  catalogMajors?: number[]
  dataMajor?: number
  upgrading: boolean
  targetImage?: string
  note?: string
}
