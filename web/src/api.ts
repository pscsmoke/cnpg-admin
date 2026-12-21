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
  support?: SupportReport
  replication?: Replication
}

// Diverged instances and failover quorum (internal/core/cluster/replication.go).
export type ReplicationLevel = 'ok' | 'warning' | 'critical'

export interface Replication {
  sync?: { method: string; number: number; dataDurability?: string; failoverQuorum: boolean }
  diverged: DivergedInstance[]
  noPromotable?: boolean
  quorum?: FailoverQuorum
  level: ReplicationLevel
  problems: string[]
}

export interface DivergedInstance {
  instance: string
  timeline: number
  primaryTimeline: number
  forkLSN?: string
  replayLSN: string
  detectedAt?: string
  parked: boolean
  pvcUID?: string
  extraWALBytes: number
  state?: string
}

export interface FailoverQuorum {
  found: boolean
  error?: string
  method?: string
  standbyNames: string[]
  primary?: string
  n: number
  w: number
  r: number
  standbys: { name: string; promotable: boolean; reason?: string }[]
  empty: boolean
  stale: boolean
  failoverAllowed: boolean
  spare: number
  verdict: string
}

// quorumHeadline mirrors Quorum.Headline in Go.
export function quorumHeadline(q?: FailoverQuorum): string {
  if (!q) return 'off'
  if (q.error) return 'unknown'
  if (q.empty) return 'failover blocked (quorum not filled in yet)'
  if (!q.failoverAllowed) return `failover blocked (R${q.r}+W${q.w} ≤ N${q.n})`
  return `failover allowed (R${q.r}+W${q.w} > N${q.n})`
}

// Versions and certificates (internal/core/support).
export type SupportLevel = 'ok' | 'warning' | 'critical' | 'unknown'

export interface VersionStatus {
  version: string
  line?: string
  latest?: string
  eol?: string
  level: SupportLevel
  text: string
}

export interface Operator {
  version?: string
  namespace?: string
  name?: string
  image?: string
  source?: string
  status: VersionStatus
  error?: string
}

export interface Certificate {
  secret: string
  purpose: string
  expires?: string
  managed: boolean
  level: SupportLevel
  text: string
}

export interface SupportReport {
  level: SupportLevel
  postgres: VersionStatus
  major?: number
  operator?: Operator
  plugins: { name: string; version: string }[]
  certificates: Certificate[]
  nextCertExpiry?: string
  certLevel: SupportLevel
  findings: { level: SupportLevel; text: string }[]
}

export function supportHeadline(r: SupportReport): string {
  for (const l of ['critical', 'warning'] as const) {
    const f = r.findings.find((x) => x.level === l)
    if (f) return f.text
  }
  return r.level === 'unknown' ? r.postgres.text : 'Supported versions, certificates fine'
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
  maintenance: { inProgress: boolean; reusePVC: boolean }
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
  grants?: Grant[]
  created: string
}

export interface Grant {
  schema?: string
  privilege: string
  role: string
  type: 'grant' | 'revoke'
}

export interface StoreServer {
  name: string
  firstRecoverability?: string
  lastSuccessful?: string
  lastFailed?: string
}

export interface StoreInfo {
  namespace: string
  name: string
  provider: 's3' | 'azure' | 'gcs' | ''
  destinationPath: string
  endpointURL?: string
  endpointCA?: string
  auth: string
  secret?: string
  retention?: string
  walCompression?: string
  dataCompression?: string
  encryption?: string
  maxParallel?: number
  clusters: string[]
  servers: StoreServer[]
  created: string
  error?: string
}

export interface BackupTargets {
  stores: StoreInfo[]
  inCore: { namespace: string; name: string; destinationPath: string; retention?: string }[]
  pluginMissing: boolean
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
  diff?: FieldChange[]
  steps: PlanStep[]
  warnings: string[]
  destructive: boolean
  confirm?: string
  manifest?: string
  expiresAt: string
  done: string
}

export interface Preset {
  name: string
  title: string
  description: string
  instances: number
  storageSize: string
  walSize?: string
  antiAffinity: string
  syncReplicas?: number
  switchoverOnUpdate: boolean
}

export interface Choice {
  name: string
  default?: boolean
  detail?: string
}

// CreateOptions mirrors provision.Options: what the new cluster form can
// offer in one namespace.
export interface CreateOptions {
  namespace: string
  presets: Preset[]
  storageClasses: Choice[]
  snapshotClasses: Choice[]
  objectStores: Choice[]
  postgresMajors: number[]
  access: Access
  notes?: string[]
}

export interface Identity {
  user: string
  groups?: string[]
  email?: string
  name?: string
  source: 'oidc' | 'kubeconfig'
}

export interface Session {
  version: string
  contexts: string[]
  planTTL: number
  auditLog: string
  // single: one person's kubeconfig. team: OIDC sign-in, each person impersonated.
  mode: 'single' | 'team'
  identity?: Identity
}

// loginURL starts team-mode sign-in and comes back to this page.
export function loginURL(): string {
  return '/auth/login?next=' + encodeURIComponent(window.location.pathname + window.location.hash)
}

export async function signOut(): Promise<void> {
  await api<void>('/auth/logout', { method: 'POST' })
  window.location.assign('/')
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
    // Team mode: the sign-in expired mid-session. Sign in again and come back.
    if (res.status === 401 && e?.code === 'login' && path !== '/api/session') {
      window.location.assign(loginURL())
    }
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
  pod?: string
}

export interface LogResult {
  pod: string
  instances: string[]
  lines: LogLine[]
  at: string
}

// Every instance's log merged by time (logs?all=true).
export interface AllLogResult {
  instances: string[]
  lines: LogLine[]
  errors?: Record<string, string>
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


export type Effect = 'reload' | 'restart' | 'rolling update' | 'in-place resize' | 'volume resize' | ''

export interface FieldChange {
  field: string
  from?: string
  to?: string
  removed?: boolean
  effect?: Effect
  note?: string
}

export interface ParameterInfo {
  name: string
  restart?: boolean
  managed?: string
}

export interface Resources {
  cpu?: string
  memory?: string
}

export interface ClusterConfig {
  namespace: string
  cluster: string
  majorVersion?: number
  instances: number
  parameters: Record<string, string>
  requests: Resources
  limits: Resources
  storageSize?: string
  storageClass?: string
  walStorageSize?: string
  primaryUpdateStrategy: string
  primaryUpdateMethod: string
  resourcesUpdateStrategy: string
  catalog?: ParameterInfo[]
}

export interface AuditRecord {
  id: string
  time: string
  interface: 'cli' | 'tui' | 'web'
  actor: { kubeUser?: string; osUser?: string; host?: string; remote?: string }
  context: string
  action: string
  namespace?: string
  cluster?: string
  title: string
  details?: { label: string; value: string }[]
  steps?: { verb: string; kind: string; namespace: string; name: string }[]
  result: 'applied' | 'failed' | 'revealed'
  error?: string
  durationMs: number
  event?: string
  prev: string
}

export interface AuditLog {
  path: string
  records: AuditRecord[]
}

export interface AuditVerify {
  report: { path: string; records: number; problems: string[] }
  lastHash: string
}

export interface AuditEvent {
  time: string
  context: string
  namespace: string
  cluster: string
  action: string
  result: string
  actor: string
  note: string
  id: string
}

export function actorText(a: AuditRecord['actor']): string {
  if (a.kubeUser) return a.kubeUser
  if (a.osUser && a.host) return `${a.osUser}@${a.host}`
  return a.osUser || '–'
}

export interface QueryAuditSettings {
  enabled: boolean
  classes: string[]
  logParameter: boolean
  logRelation: boolean
  logCatalog: boolean
  parameters: Record<string, string>
  logStatement?: string
  image?: string
}

export interface QueryAuditInfo {
  settings: QueryAuditSettings
  classes: string[]
  defaultClasses: string[]
}

export interface AuditEntry {
  time: string
  pod: string
  user: string
  database: string
  client?: string
  auditType: string
  statementId: string
  substatementId: string
  class: string
  command: string
  objectType?: string
  objectName?: string
  statement: string
  parameter?: string
}

export interface AuditResult {
  instances: string[]
  entries: AuditEntry[]
  scanned: number
  errors: string[]
  at: string
}

export type MetricLevel = 'ok' | 'warning' | 'critical' | ''
export type MetricUnit = 'bool' | 'count' | 'percent' | 'per_sec' | 'per_min' | 'seconds' | 'bytes' | 'bytes_per_sec'

export interface MetricDefinition {
  signal: string
  title: string
  help: string
  unit: MetricUnit
  below?: boolean
  warn?: number
  crit?: number
  role?: 'primary' | 'replica'
  rate?: boolean
  additive?: boolean
}

export interface MetricFinding {
  signal?: string
  pod: string
  level: MetricLevel
  value?: number
  message: string
}

export interface MetricInstance {
  pod: string
  role: string
  error?: string
  values: Record<string, number>
  levels: Record<string, MetricLevel>
}

export interface MetricSnapshot {
  namespace: string
  cluster: string
  at: string
  instances: MetricInstance[]
  values: Record<string, number>
  level: MetricLevel
  findings: MetricFinding[]
}

export interface MetricPoint {
  at: string
  values: Record<string, number>
  instances: Record<string, Record<string, number>>
}

export interface MetricSource {
  kind: 'exporter' | 'prometheus' | 'azure' | 'aws'
  url?: string
  ranges: boolean
}

export interface ClusterMetrics {
  definitions: MetricDefinition[]
  snapshot: MetricSnapshot
  source: MetricSource
  history: MetricPoint[]
}

export interface FleetMetric {
  level: MetricLevel
  values?: Record<string, number>
  findings?: MetricFinding[]
  spark?: Record<string, (number | null)[]>
  error?: string
  code?: string
}

export interface FleetMetrics {
  at: string
  clusters: Record<string, FleetMetric>
}

// formatMetric mirrors metrics.Format in internal/core/metrics.
export function formatMetric(unit: MetricUnit, v: number | undefined | null): string {
  if (v === undefined || v === null || Number.isNaN(v)) return '–'
  const trim = (x: number) => (x === 0 ? '0' : x >= 100 ? x.toFixed(0) : x >= 10 ? x.toFixed(1) : x.toFixed(2))
  const bytes = (x: number) => {
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
    let i = 0
    while (x >= 1024 && i < units.length - 1) {
      x /= 1024
      i++
    }
    return i === 0 ? `${x.toFixed(0)} B` : `${x.toFixed(1)} ${units[i]}`
  }
  switch (unit) {
    case 'bool':
      return v >= 0.5 ? 'yes' : 'no'
    case 'percent':
      return `${v.toFixed(0)}%`
    case 'per_sec':
      return `${trim(v)}/s`
    case 'per_min':
      return `${trim(v)}/min`
    case 'seconds':
      return v >= 86400 ? `${(v / 86400).toFixed(1)}d` : v >= 3600 ? `${(v / 3600).toFixed(1)}h` : v >= 60 ? `${(v / 60).toFixed(1)}m` : `${v.toFixed(0)}s`
    case 'bytes':
      return bytes(v)
    case 'bytes_per_sec':
      return `${bytes(v)}/s`
  }
  const a = Math.abs(v)
  return a >= 1e9 ? `${(v / 1e9).toFixed(2)}B` : a >= 1e6 ? `${(v / 1e6).toFixed(1)}M` : a >= 1e4 ? `${(v / 1e3).toFixed(1)}k` : v.toFixed(0)
}

// Monitoring setup: the configuration that gets metrics into a backend.
export type MonitoringTarget = 'podmonitor' | 'azure' | 'otel' | 'scrape-config'

export interface MonitoringRequest {
  target?: MonitoringTarget
  labels?: Record<string, string>
  remoteWrite?: string
  region?: string
  roleArn?: string
  tokenSecret?: string
  collectorNamespace?: string
  volumeStats?: boolean
}

export interface MonitoringSetupView {
  environment: { podMonitor: boolean; azurePodMonitor: boolean; selectorLabels?: Record<string, string>; notes?: string[] }
  targets: MonitoringTarget[]
  setup?: {
    target: MonitoringTarget
    interval: string
    files: { name: string; content: string }[]
    notes: string[]
    queryUrl?: string
  }
  error?: string
}

export interface MonitoringCheck {
  source: MetricSource
  instances: { namespace: string; cluster: string; pod: string; found: boolean; up: boolean; volume: boolean; error?: string }[]
  ok: boolean
  hints: string[]
}

// Read-only inspection (internal/core/inspect).
export interface LiveConnections {
  total: number
  active: number
  idle: number
  idleInTransaction: number
  waitingOnLock: number
  oldestXactSeconds: number
  byInstance?: Record<string, number>
}

export interface LiveDatabase {
  name: string
  owner: string
  sizeBytes: number | null
  encoding: string
  collate: string
  ctype: string
  localeProvider?: string
  locale?: string
  connectionLimit: number
  allowConnections: boolean
  isTemplate: boolean
  tablespace: string
  xidAge: number
  exists: boolean
  managedBy: '' | 'Database' | 'bootstrap' | 'system'
  resource?: string
  resourceStatus?: string
  connections: LiveConnections
  drift: number
}

export interface LiveRole {
  name: string
  superuser: boolean
  login: boolean
  inRoles: string[]
  exists: boolean
  managedBy: string
  resource?: string
  drift: number
}

export interface Drift {
  kind: 'database' | 'role' | 'extension' | 'schema'
  database?: string
  name: string
  resource: string
  problem: 'missing' | 'unexpected' | 'mismatch'
  field?: string
  declared?: string
  actual?: string
  note?: string
}

export interface InspectReport {
  context?: string
  namespace: string
  cluster: string
  instance: string
  primary: boolean
  version: string
  maxConnections: number
  collectedAt: string
  instances: { pod: string; primary: boolean; connections: number; error?: string }[]
  databases: LiveDatabase[]
  roles: LiveRole[]
  drift: Drift[]
  warnings?: string[]
}

export interface DatabaseDetail {
  namespace: string
  cluster: string
  instance: string
  database: LiveDatabase
  drift: Drift[]
  sessions: { instance: string; user: string; application: string; state: string; count: number; waitingOnLock: number; oldestXactSeconds: number }[]
  extensions: { name: string; version: string; schema: string }[]
  schemas: { name: string; owner: string }[]
  tables: { schema: string; name: string; totalBytes: number; tableBytes: number; estimatedRows: number }[]
  stats?: { commits: number; rollbacks: number; blocksHit: number; blocksRead: number; deadlocks: number; tempBytes: number; statsReset?: string }
  warnings?: string[]
}

// Read-only query console (internal/core/console).
export interface ConsoleResult {
  instance: string
  primary: boolean
  database: string
  role: string
  columns: { name: string; type: string }[]
  rows: (string | null)[][]
  truncated: boolean
  command: string
  durationMs: number
}

export interface SyncConfig {
  method: 'any' | 'first'
  number: number
  maxStandbyNamesFromCluster?: number
  standbyNamesPre?: string[]
  standbyNamesPost?: string[]
  dataDurability?: '' | 'required' | 'preferred'
  failoverQuorum: boolean
  podFailureDomainKeys?: string[]
  nodeFailureDomainKeys?: string[]
}

export interface FailureDomain {
  key: string
  source: 'pod' | 'node'
  values: Record<string, string>
  missing?: string[]
  inUse: boolean
}

export interface SyncInfo {
  namespace: string
  cluster: string
  instances: number
  primary?: string
  enabled: boolean
  summary: string
  synchronous?: SyncConfig
  minSyncReplicas?: number
  maxSyncReplicas?: number
  domains?: FailureDomain[]
  warnings?: string[]
}

export interface ServiceStatus {
  name: string
  selector: 'rw' | 'r' | 'ro'
  default: boolean
  enabled: boolean
  type: string
  updateStrategy?: string
  annotations?: Record<string, string>
  sourceRanges?: string[]
  exists: boolean
  addresses?: string[]
  pending?: boolean
}

export interface ServiceSet {
  namespace: string
  cluster: string
  services: ServiceStatus[]
  warnings?: string[]
}

export interface CatalogImage {
  major: number
  image: string
  version?: string
  pinned: boolean
  extensions?: string[]
}

export interface CatalogUser {
  kind: 'Cluster' | 'Pooler'
  namespace: string
  name: string
  major?: number
  key?: string
}

export interface ImageCatalog {
  kind: 'ImageCatalog' | 'ClusterImageCatalog'
  namespace?: string
  name: string
  images: CatalogImage[]
  components?: { key: string; image: string }[]
  users?: CatalogUser[]
}

export interface SlotsInfo {
  namespace: string
  cluster: string
  major?: number
  highAvailability: boolean
  slotPrefix: string
  synchronizeLogicalDecoding: boolean
  synchronizeReplicas: boolean
  excludePatterns?: string[]
  updateInterval: number
  hotStandbyFeedback?: string
  failoverSlots: boolean
  summary: string
  warnings?: string[]
}

export interface Placement {
  instance: string
  primary?: boolean
  node?: string
  zone?: string
}

export interface SchedulingInfo {
  namespace: string
  cluster: string
  instances: number
  antiAffinity: 'off' | 'preferred' | 'required'
  topologyKey: string
  nodeSelector?: Record<string, string>
  tolerations?: string[]
  zoneSpread: 'off' | 'preferred' | 'required'
  otherSpread?: number
  priorityClassName?: string
  pdb: boolean
  primaryUpdateStrategy: string
  primaryUpdateMethod: string
  hasCustomAffinity?: boolean
  placement?: Placement[]
  matchingNodes: number
  warnings?: string[]
}

export interface MaintenanceRun {
  name: string
  kind: 'Job' | 'CronJob'
  task: string
  schedule?: string
  timeZone?: string
  suspended?: boolean
  state: string
  started?: string
  finished?: string
  lastRun?: string
  lastSuccess?: string
  owner?: string
}

export interface MaintenanceList {
  runs: MaintenanceRun[]
  tasks: string[]
}

export interface TuningSuggestion {
  name: string
  current: string
  suggested: string
  default?: boolean
  restart?: boolean
  reason: string
}

export interface TuningAdvice {
  namespace: string
  cluster: string
  workload: string
  memory: string
  cpu?: string
  maxConnections: number
  walVolume?: string
  suggestions: TuningSuggestion[]
  fine?: string[]
  notes?: string[]
}

export interface ForecastTrend {
  now: number
  perDay: number
  in30Days: number
  in90Days: number
  fit: number
  points: number
}

export interface ForecastVolume {
  pod: string
  role?: string
  usedPct: ForecastTrend
  daysUntilFull?: number
  fullAt?: string
  level: string
}

export interface Forecast {
  namespace: string
  cluster: string
  at: string
  window: string
  volumes: ForecastVolume[]
  database?: ForecastTrend
  wal?: ForecastTrend
  soonest?: number
  level: string
  notes?: string[]
}

export interface ExtensionImage {
  name: string
  image?: string
  resolved?: string
  pullPolicy?: string
  controlPath?: string[]
  libraryPath?: string[]
  ldLibraryPath?: string[]
  binPath?: string[]
  env?: string[]
  source: string
  mountPath: string
}

export interface ExtensionsInfo {
  namespace: string
  cluster: string
  major?: number
  supported: boolean
  requirements: string
  catalog?: string
  items: ExtensionImage[]
  offered?: ExtensionImage[]
  preload?: string[]
  databases?: { object: string; database: string; extensions?: string[] }[]
  warnings?: string[]
}

export interface FiringAlert {
  name: string
  state: string
  severity?: string
  namespace: string
  cluster?: string
  pod?: string
  since?: string
  summary?: string
  check?: string
  labels?: Record<string, string>
}

export interface AlertsResponse {
  context: string
  alerts: FiringAlert[]
  hidden?: number
}

export interface PgSession {
  instance: string
  pid: number
  user: string
  database: string
  application: string
  client: string
  state: string
  waitType?: string
  wait?: string
  xactSeconds?: number
  querySeconds?: number
  stateSeconds?: number
  blockedBy?: number[]
  blocking?: number
  query: string
}

export interface SessionReport {
  namespace: string
  cluster: string
  instances: string[]
  collectedAt: string
  sessions: PgSession[]
  total: number
  blocked: number
  blockers?: string[]
  longestXactSeconds: number
  warnings?: string[]
}

export interface PgStatement {
  queryId: string
  user: string
  database: string
  calls: number
  totalMs: number
  meanMs: number
  rows: number
  blocksHit: number
  blocksRead: number
  tempBlocksWritten: number
  query: string
  sharePct: number
}

export interface StatementReport {
  namespace: string
  cluster: string
  instance: string
  database?: string
  order: string
  collectedAt: string
  available: boolean
  hint?: string
  statements: PgStatement[]
}
