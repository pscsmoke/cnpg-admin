import { useState } from 'react'
import {
  api,
  clusterPath,
  errorText,
  type Access,
  type Backup,
  type ClusterDetail,
  type Database,
  type Plan,
  type Pooler,
  type Role,
  type Schedule,
  type StoreInfo,
  type SupportReport,
  headline,
  supportHeadline,
} from './api'
import {
  BackupForm,
  CredentialsPanel,
  DeleteClusterForm,
  DestroyInstanceForm,
  FenceForm,
  HibernateForm,
  Logs,
  MaintenanceForm,
  ReplicaClusterForm,
  RestartForm,
  ScaleForm,
  SwitchoverForm,
} from './Operations'
import { ClusterAdminAudit, QueryAuditCard, StatementsCard } from './QueryAudit'
import { BackupHealthCard, ScheduleForm, SchedulesCard } from './Schedules'
import { AttachForm, BackupTargetCard, PermissionsForm, ReloadForm, StoreForm } from './Targets'
import { PoolerForm, PoolersCard, UpgradeCard } from './Poolers'
import { ConfigEditor } from './Config'
import { TuningCard } from './Tuning'
import { ConsoleCard, InspectCard } from './Inspect'
import { ClientCertsCard } from './ClientCerts'
import { DatabaseCreateForm, DatabaseDropForm, RestoreForm, RoleCreateForm, RoleDropForm } from './Forms'
import { ago, duration, when } from './format'
import { useLoad } from './hooks'
import { ForeignDataTab, LogicalTab } from './Logical'
import { MetricsTab } from './Metrics'
import { ForecastCard } from './Forecast'
import { ServicesCard } from './Services'
import { CatalogsCard } from './Catalogs'
import { MaintenanceCard } from './Maintenance'
import { SchedulingCard } from './Scheduling'
import { SlotsCard } from './Slots'
import { SessionsCard, TopStatementsCard } from './Activity'
import { AlertsCard } from './Alerts'
import { ExtensionsCard } from './Extensions'
import { DeleteBackupsButton, failedCount, planBackupDelete, RetentionCard, SyncReplicationCard } from './SyncReplication'
import { MonitoringCard } from './Monitoring'
import { LogExportCard, PgbenchForm, PoolerInsights, ReplicaCreateForm } from './Extras'
import { ReplicationCard } from './Replication'
import { PlanDialog } from './PlanDialog'
import { href } from './router'
import { ActionButton, Alert, BackupBadge, Empty, HealthBadge, Modal, ReplicationBadge, Spinner, Status, SupportBadge } from './ui'

const REFRESH_MS = 15000

export const TABS = [
  ['overview', 'Overview'],
  ['metrics', 'Metrics'],
  ['backups', 'Backups'],
  ['databases', 'Databases'],
  ['inspect', 'Inspect'],
  ['activity', 'Activity'],
  ['console', 'Console'],
  ['roles', 'Roles'],
  ['certs', 'Certificates'],
  ['poolers', 'Poolers'],
  ['logical', 'Logical'],
  ['foreign', 'FDW'],
  ['config', 'Config'],
  ['logs', 'Logs'],
  ['upgrade', 'Upgrade'],
  ['audit', 'Audit'],
  ['restore', 'Restore'],
] as const

type Dialog =
  | { kind: 'createDatabase' }
  | { kind: 'dropDatabase'; db: Database }
  | { kind: 'createRole' }
  | { kind: 'dropRole'; role: Role }
  | { kind: 'backup' }
  | { kind: 'switchover'; target?: string }
  | { kind: 'scale' }
  | { kind: 'credentials' }
  | { kind: 'hibernate' }
  | { kind: 'fence'; target?: string }
  | { kind: 'restart'; target?: string }
  | { kind: 'destroy'; target?: string }
  | { kind: 'maintenance' }
  | { kind: 'replica' }
  | { kind: 'scheduleCreate' }
  | { kind: 'scheduleEdit'; schedule: Schedule }
  | { kind: 'delete' }
  | { kind: 'poolerCreate' }
  | { kind: 'poolerEdit'; pooler: Pooler }
  | { kind: 'replicaCreate' }
  | { kind: 'pgbench' }
  | { kind: 'storeCreate' }
  | { kind: 'storeEdit'; store: StoreInfo }
  | { kind: 'attach'; stores: string[]; store?: string }
  | { kind: 'reload' }
  | { kind: 'permissions'; db: Database }

export function ClusterPage({ context, namespace, name, tab }: { context: string; namespace: string; name: string; tab: string }) {
  const base = clusterPath(context, namespace, name)
  const key = base
  const detail = useLoad(() => api<ClusterDetail>(base), key, REFRESH_MS)
  const access = useLoad(() => api<Access>(`${base}/access`), key)
  const [plan, setPlan] = useState<Plan>()
  const [dialog, setDialog] = useState<Dialog>()
  const [restoreBackup, setRestoreBackup] = useState<string>()
  const [bump, setBump] = useState(0)

  const go = (t: string) => {
    window.location.hash = href({ page: 'cluster', context, namespace, name, tab: t })
  }
  const planned = (p: Plan) => {
    setDialog(undefined)
    setPlan(p)
  }
  const a = access.data

  const d = detail.data
  return (
    <main className="page">
      <div className="page-head">
        <div>
          <h1>
            {name} {d && <HealthBadge health={d.health} />}
          </h1>
          {d && (
            <p className="muted">
              {d.health === 'Degraded' && d.phase === 'Cluster in healthy state'
                ? `${d.readyInstances} of ${d.instances} instances ready`
                : d.phase || 'No status yet'}
              {d.phaseReason ? ` · ${d.phaseReason}` : ''}
              {d.replicaCluster ? ' · replica cluster' : ''}
              {d.hibernation === 'on' ? (d.hibernated ? ' · hibernated' : ' · hibernating') : ''}
            </p>
          )}
        </div>
        <div className="toolbar">
          {d && (
            <>
              <ActionButton access={a?.backup} onClick={() => setDialog({ kind: 'backup' })}>
                Back up now…
              </ActionButton>
              <ActionButton access={a?.switchover} onClick={() => setDialog({ kind: 'switchover' })}>
                Switch over…
              </ActionButton>
              <ActionButton access={a?.scale} onClick={() => setDialog({ kind: 'scale' })}>
                Scale…
              </ActionButton>
              <ActionButton access={a?.lifecycle} onClick={() => setDialog({ kind: 'restart' })}>
                Restart…
              </ActionButton>
              <ActionButton access={a?.lifecycle} onClick={() => setDialog({ kind: 'fence' })}>
                Fence…
              </ActionButton>
              <ActionButton access={a?.lifecycle} onClick={() => setDialog({ kind: 'maintenance' })}>
                {d.maintenance.inProgress ? 'End maintenance…' : 'Node maintenance…'}
              </ActionButton>
              <ActionButton access={a?.lifecycle} danger={d.hibernation !== 'on'} onClick={() => setDialog({ kind: 'hibernate' })}>
                {d.hibernation === 'on' ? 'Wake up…' : 'Hibernate…'}
              </ActionButton>
              <ActionButton access={a?.restore} onClick={() => setDialog({ kind: 'replicaCreate' })}>
                New replica cluster…
              </ActionButton>
              <ActionButton access={a?.createJob} onClick={() => setDialog({ kind: 'pgbench' })}>
                pgbench…
              </ActionButton>
              {(d.topology.replica || d.topology.distributed) && (
                <ActionButton access={a?.lifecycle} onClick={() => setDialog({ kind: 'replica' })}>
                  {d.topology.replica ? 'Promote cluster…' : 'Demote cluster…'}
                </ActionButton>
              )}
              <a
                className="btn btn-secondary"
                href={`${base}/report`}
                download
                title="Download a diagnostics report (Markdown): status, versions, certificates, backups, pods, events and recent logs. No secrets."
              >
                Diagnostics report
              </a>
              <ActionButton access={a?.deleteCluster} danger onClick={() => setDialog({ kind: 'delete' })}>
                Delete…
              </ActionButton>
            </>
          )}
          <button type="button" className="btn btn-secondary" onClick={detail.reload} disabled={detail.loading}>
            {detail.loading ? <Spinner /> : 'Refresh'}
          </button>
        </div>
      </div>

      {detail.error && <Alert>{detail.data ? `Could not refresh: ${detail.error}` : detail.error}</Alert>}
      {access.error && <Alert kind="warn">Could not check your permissions ({access.error}). The API server still checks every change.</Alert>}

      <div className="tabs" role="tablist">
        {TABS.map(([id, label]) => (
          <button key={id} type="button" role="tab" aria-selected={tab === id} className={`tab ${tab === id ? 'tab-on' : ''}`} onClick={() => go(id)}>
            {label}
          </button>
        ))}
      </div>

      {!d && detail.loading && (
        <Empty>
          <Spinner /> Loading cluster…
        </Empty>
      )}

      {d && tab === 'overview' && (
        <Overview
          d={d}
          access={a}
          onSwitchover={(target) => setDialog({ kind: 'switchover', target })}
          onRestart={(target) => setDialog({ kind: 'restart', target })}
          onFence={(target) => setDialog({ kind: 'fence', target })}
          onDestroy={(target) => setDialog({ kind: 'destroy', target })}
          onCredentials={() => setDialog({ kind: 'credentials' })}
          onBackups={() => go('backups')}
        />
      )}
      {d && tab === 'overview' && <AlertsCard context={context} namespace={namespace} name={name} />}
      {d && tab === 'metrics' && <MetricsTab base={base} />}
      {d && tab === 'metrics' && <ForecastCard base={base} />}
      {d && tab === 'metrics' && <MonitoringCard base={base} onPlanned={planned} />}
      {d && tab === 'logs' && <Logs base={base} cluster={d} access={a} />}
      {d && tab === 'logs' && <LogExportCard path={base} what="cluster" canEdit={a?.editCluster} bump={bump} onPlanned={planned} />}
      {d && tab === 'poolers' && (
        <PoolersCard
          base={base}
          access={a}
          bump={bump}
          onCreate={() => setDialog({ kind: 'poolerCreate' })}
          onEdit={(pooler) => setDialog({ kind: 'poolerEdit', pooler })}
          onPlanned={planned}
        />
      )}
      {d && tab === 'poolers' && <PoolerInsights base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'logical' && <LogicalTab base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'foreign' && <ForeignDataTab base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'upgrade' && <UpgradeCard key={bump} base={base} cluster={name} access={a} onPlanned={planned} />}
      {d && tab === 'upgrade' && <CatalogsCard context={context} namespace={namespace} base={base} cluster={name} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'audit' && <QueryAuditCard key={`qa#${bump}`} base={base} access={a} onPlanned={planned} />}
      {d && tab === 'audit' && <StatementsCard base={base} cluster={d} access={a} />}
      {d && tab === 'audit' && <ClusterAdminAudit context={context} namespace={namespace} name={name} bump={bump} />}
      {d && tab === 'backups' && d.backupHealth && <BackupHealthCard h={d.backupHealth} />}
      {d && tab === 'backups' && (
        <BackupTargetCard
          base={base}
          cluster={name}
          current={d.backupHealth?.objectStore?.name}
          access={a}
          bump={bump}
          onCreate={() => setDialog({ kind: 'storeCreate' })}
          onEdit={(store) => setDialog({ kind: 'storeEdit', store })}
          onAttach={(stores, store) => setDialog({ kind: 'attach', stores, store })}
          onPlanned={planned}
        />
      )}
      {d && tab === 'backups' && d.backupHealth && (
        <SchedulesCard
          base={base}
          h={d.backupHealth}
          access={a}
          onCreate={() => setDialog({ kind: 'scheduleCreate' })}
          onEdit={(schedule) => setDialog({ kind: 'scheduleEdit', schedule })}
          onPlanned={planned}
        />
      )}
      {d && tab === 'backups' && d.backupHealth && (d.backupHealth.objectStore || d.backupHealth.methods.some((m) => m.method === 'barmanObjectStore')) && (
        <RetentionCard base={base} current={d.backupHealth.retention} objectStore={d.backupHealth.objectStore?.name} access={a} onPlanned={planned} />
      )}
      {d && tab === 'backups' && (
        <Backups
          base={base}
          canRestore={a?.restore}
          access={a}
          onPlanned={planned}
          bump={bump}
          onRestore={(b) => {
            setRestoreBackup(b)
            go('restore')
          }}
        />
      )}
      {d && tab === 'databases' && (
        <Databases
          base={base}
          access={a}
          bump={bump}
          onCreate={() => setDialog({ kind: 'createDatabase' })}
          onDrop={(db) => setDialog({ kind: 'dropDatabase', db })}
          onPermissions={(db) => setDialog({ kind: 'permissions', db })}
        />
      )}
      {d && tab === 'databases' && <MaintenanceCard base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'databases' && <ExtensionsCard base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'roles' && (
        <Roles
          base={base}
          access={a}
          bump={bump}
          onCreate={() => setDialog({ kind: 'createRole' })}
          onDrop={(role) => setDialog({ kind: 'dropRole', role })}
        />
      )}
      {d && tab === 'inspect' && <InspectCard key={`inspect#${bump}`} base={base} access={a} />}
      {d && tab === 'activity' && <SessionsCard base={base} access={a} />}
      {d && tab === 'activity' && <TopStatementsCard base={base} access={a} />}
      {d && tab === 'console' && <ConsoleCard base={base} cluster={d} access={a} onPlanned={planned} />}
      {d && tab === 'certs' && <ClientCertsCard base={base} cluster={name} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && <ServicesCard base={base} cluster={name} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && <SyncReplicationCard base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && <SlotsCard base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && <SchedulingCard base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && <ConfigEditor base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && <TuningCard base={base} access={a} bump={bump} onPlanned={planned} />}
      {d && tab === 'config' && (
        <section className="card">
          <div className="card-head">
            <div>
              <h2>Reload</h2>
              <p className="muted">
                Have the operator reconcile the cluster and each instance reread its configuration, Secrets and ConfigMaps, as{' '}
                <code>kubectl cnpg reload</code> does. Nothing restarts.
              </p>
            </div>
            <ActionButton access={a?.lifecycle} onClick={() => setDialog({ kind: 'reload' })}>
              Reload…
            </ActionButton>
          </div>
        </section>
      )}
      {d && tab === 'restore' && (
        <section className="card">
          <h2>Restore into a new cluster</h2>
          <p className="muted">
            Restore never changes <strong>{name}</strong>. It creates a new cluster from its backups and WAL archive, to the latest
            point or to a point in time. The new cluster does not archive WAL unless you say where.
          </p>
          {a?.restore && !a.restore.allowed && <Alert kind="warn">You cannot create clusters in {namespace}: {a.restore.reason}</Alert>}
          <RestoreForm base={base} cluster={d} initialBackup={restoreBackup} onPlanned={planned} />
        </section>
      )}

      {dialog?.kind === 'createDatabase' && (
        <Modal title={`New database on ${name}`} onClose={() => setDialog(undefined)} wide>
          <DatabaseCreateForm base={base} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'dropDatabase' && (
        <Modal title={`Drop database ${dialog.db.name}`} onClose={() => setDialog(undefined)}>
          <DatabaseDropForm base={base} db={dialog.db} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'createRole' && (
        <Modal title={`New role on ${name}`} onClose={() => setDialog(undefined)} wide>
          <RoleCreateForm base={base} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'dropRole' && (
        <Modal title={`Drop role ${dialog.role.name}`} onClose={() => setDialog(undefined)}>
          <RoleDropForm base={base} role={dialog.role} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'backup' && (
        <Modal title={`Back up ${name} now`} onClose={() => setDialog(undefined)}>
          <BackupForm base={base} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'scheduleCreate' && d?.backupHealth && (
        <Modal title={`Schedule backups of ${name}`} onClose={() => setDialog(undefined)} wide>
          <ScheduleForm base={base} cluster={name} h={d.backupHealth} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'scheduleEdit' && d?.backupHealth && (
        <Modal title={`Edit schedule ${dialog.schedule.name}`} onClose={() => setDialog(undefined)} wide>
          <ScheduleForm base={base} cluster={name} h={d.backupHealth} edit={dialog.schedule} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'storeCreate' && (
        <Modal title="New backup target" onClose={() => setDialog(undefined)} wide>
          <StoreForm base={base} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'storeEdit' && (
        <Modal title={`Edit backup target ${dialog.store.name}`} onClose={() => setDialog(undefined)} wide>
          <StoreForm base={base} edit={dialog.store} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'attach' && (
        <Modal title={`Archive ${name} to a backup target`} onClose={() => setDialog(undefined)}>
          <AttachForm base={base} cluster={name} stores={dialog.stores} initial={dialog.store} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'reload' && (
        <Modal title={`Reload ${name}`} onClose={() => setDialog(undefined)}>
          <ReloadForm base={base} cluster={name} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'permissions' && (
        <Modal title={`Permissions on ${dialog.db.name}`} onClose={() => setDialog(undefined)} wide>
          <PermissionsForm base={base} db={dialog.db} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'poolerCreate' && (
        <Modal title={`New pooler for ${name}`} onClose={() => setDialog(undefined)} wide>
          <PoolerForm base={base} cluster={name} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'poolerEdit' && (
        <Modal title={`Edit pooler ${dialog.pooler.name}`} onClose={() => setDialog(undefined)} wide>
          <PoolerForm base={base} cluster={name} edit={dialog.pooler} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'switchover' && d && (
        <Modal title={`Switch over ${name}`} onClose={() => setDialog(undefined)}>
          <SwitchoverForm base={base} cluster={d} initial={dialog.target} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'scale' && d && (
        <Modal title={`Scale ${name}`} onClose={() => setDialog(undefined)}>
          <ScaleForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'hibernate' && d && (
        <Modal title={d.hibernation === 'on' ? `Wake up ${name}` : `Hibernate ${name}`} onClose={() => setDialog(undefined)}>
          <HibernateForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'fence' && d && (
        <Modal title={`Fence or unfence instances of ${name}`} onClose={() => setDialog(undefined)}>
          <FenceForm base={base} cluster={d} access={a} initial={dialog.target} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'restart' && d && (
        <Modal title={`Restart ${name}`} onClose={() => setDialog(undefined)}>
          <RestartForm base={base} cluster={d} access={a} initial={dialog.target} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'destroy' && d && (
        <Modal title={`Destroy an instance of ${name}`} onClose={() => setDialog(undefined)}>
          <DestroyInstanceForm base={base} cluster={d} access={a} initial={dialog.target} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'maintenance' && d && (
        <Modal title={`Node maintenance window of ${name}`} onClose={() => setDialog(undefined)}>
          <MaintenanceForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'replica' && d && (
        <Modal title={d.topology.replica ? `Promote replica cluster ${name}` : `Demote cluster ${name}`} onClose={() => setDialog(undefined)}>
          <ReplicaClusterForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'replicaCreate' && d && (
        <Modal title={`New replica cluster of ${name}`} onClose={() => setDialog(undefined)} wide>
          <ReplicaCreateForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'pgbench' && d && (
        <Modal title={`pgbench against ${name}`} onClose={() => setDialog(undefined)} wide>
          <PgbenchForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'delete' && d && (
        <Modal title={`Delete cluster ${name}`} onClose={() => setDialog(undefined)}>
          <DeleteClusterForm base={base} cluster={d} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'credentials' && d && (
        <Modal title={`Connect to ${name}`} onClose={() => setDialog(undefined)} wide>
          <CredentialsPanel base={base} cluster={d} access={a} />
        </Modal>
      )}
      {plan && (
        <PlanDialog
          plan={plan}
          onClose={() => setPlan(undefined)}
          onApplied={() => {
            if (plan.kind === 'cluster.delete') {
              window.location.hash = '#/'
              return
            }
            setBump((b) => b + 1)
            detail.reload()
          }}
        />
      )}
    </main>
  )
}

function Overview({
  d,
  access,
  onSwitchover,
  onRestart,
  onFence,
  onDestroy,
  onCredentials,
  onBackups,
}: {
  d: ClusterDetail
  access?: Access
  onSwitchover: (target: string) => void
  onRestart: (target: string) => void
  onFence: (target: string) => void
  onDestroy: (target: string) => void
  onCredentials: () => void
  onBackups: () => void
}) {
  const bh = d.backupHealth
  const rp = d.replication
  const diverged = new Set(rp?.diverged.map((v) => v.instance) ?? [])
  const fqdn = (svc: string) => `${svc}.${d.namespace}.svc`
  return (
    <>
      <div className="stats">
        <Stat label="Ready instances" value={`${d.readyInstances}/${d.instances}`} warn={d.readyInstances < d.instances} />
        <Stat label="Primary" value={d.primary || '–'} mono />
        <Stat label="Image" value={d.image || '–'} mono />
        <Stat label="Timeline" value={d.timeline ? String(d.timeline) : '–'} />
        <Stat label="Storage" value={[d.storageSize, d.storageClass].filter(Boolean).join(' · ') || '–'} />
        <Stat label="Last backup" value={d.lastBackup ? `${ago(d.lastBackup)} ago` : 'never'} title={when(d.lastBackup)} warn={!d.lastBackup} />
        <Stat label="Backup health" value={bh ? bh.level : '–'} title={bh ? headline(bh) : undefined} warn={!!bh && bh.level !== 'ok'} />
        <Stat label="Restorable from" value={d.firstRecoverability ? when(d.firstRecoverability) : '–'} />
        <Stat
          label="PostgreSQL"
          value={d.support?.postgres.version || '–'}
          title={d.support?.postgres.text}
          warn={!!d.support && (d.support.postgres.level === 'warning' || d.support.postgres.level === 'critical')}
        />
        <Stat
          label="Next cert expiry"
          value={d.support?.nextCertExpiry ? expiresIn(d.support.nextCertExpiry) : '–'}
          title={d.support?.nextCertExpiry ? when(d.support.nextCertExpiry) : undefined}
          warn={!!d.support && (d.support.certLevel === 'warning' || d.support.certLevel === 'critical')}
        />
        <Stat label="Age" value={ago(d.created)} title={when(d.created)} />
      </div>

      {d.targetPrimary && d.targetPrimary !== d.primary && (
        <Alert kind="info">
          Switching primary to <code>{d.targetPrimary}</code>.
        </Alert>
      )}
      {d.hibernation === 'on' && (
        <Alert kind="warn">
          {d.hibernated ? 'Hibernated: ' : 'Hibernating: '}no pods run and the database is down. The volumes are kept; use Wake up… to bring it
          back.
        </Alert>
      )}
      {d.fenced.length > 0 && (
        <Alert kind="warn">
          Fenced: {d.fenced.includes('*') ? 'every instance' : d.fenced.join(', ')}. PostgreSQL is stopped there until you unfence it.
        </Alert>
      )}
      {d.fencedError && <Alert>{d.fencedError}</Alert>}
      {d.maintenance.inProgress && (
        <Alert kind="warn">
          {d.maintenance.reusePVC
            ? 'Node maintenance window open, reusePVC on: an instance on a drained node waits for the node to come back.'
            : 'Node maintenance window open, reusePVC off: an instance on a drained node is rebuilt elsewhere on a new volume.'}{' '}
          Self-healing and PodDisruptionBudgets are limited until you end it.
        </Alert>
      )}
      {(d.topology.replica || d.topology.distributed) && (
        <Alert kind="info">
          {!d.topology.distributed
            ? `Standalone replica cluster, replicating from ${d.topology.source}.`
            : d.topology.replica
              ? `Replica cluster in a distributed topology; the primary cluster is ${d.topology.primary}.`
              : `Primary cluster of a distributed topology${d.topology.demotionToken ? ' (a demotion token is present)' : ''}.`}
        </Alert>
      )}
      {bh && bh.level !== 'ok' && (
        <Alert kind={bh.level === 'critical' ? 'error' : 'warn'}>
          <BackupBadge health={bh} /> {headline(bh)}{' '}
          <button type="button" className="link" onClick={onBackups}>
            Backup details
          </button>
        </Alert>
      )}
      {d.support && (d.support.level === 'warning' || d.support.level === 'critical') && (
        <Alert kind={d.support.level === 'critical' ? 'error' : 'warn'}>
          <SupportBadge report={d.support} /> {supportHeadline(d.support)}
          {d.support.findings.length > 1 && ` (and ${d.support.findings.length - 1} more below)`}
        </Alert>
      )}
      {rp && rp.level !== 'ok' && (
        <Alert kind={rp.level === 'critical' ? 'error' : 'warn'}>
          <ReplicationBadge r={rp} /> {rp.problems[0]}
          {rp.problems.length > 1 && ` (and ${rp.problems.length - 1} more)`}.{' '}
          <button type="button" className="link" onClick={() => document.getElementById('replication')?.scrollIntoView({ behavior: 'smooth' })}>
            Failover readiness
          </button>
        </Alert>
      )}
      {!bh && d.lastFailedBackup && (!d.lastBackup || Date.parse(d.lastFailedBackup) > Date.parse(d.lastBackup)) && (
        <Alert kind="warn">The last backup failed at {when(d.lastFailedBackup)}.</Alert>
      )}

      <div className="grid-2">
        <section className="card">
          <h2>Instances</h2>
          {d.instanceList.length === 0 ? (
            <Empty>No instances reported yet.</Empty>
          ) : (
            <table className="table compact">
              <thead>
                <tr>
                  <th>Pod</th>
                  <th>Role</th>
                  <th>Status</th>
                  <th>Timeline</th>
                  <th>IP</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {d.instanceList.map((i) => (
                  <tr key={i.name}>
                    <td className="mono">{i.name}</td>
                    <td>{i.role === 'primary' ? <strong>primary</strong> : i.role}</td>
                    <td>
                      <Status value={diverged.has(i.name) ? 'diverged' : i.fenced ? 'fenced' : i.status} />
                    </td>
                    <td>{i.timeline ?? '–'}</td>
                    <td className="mono">{i.ip || '–'}</td>
                    <td className="right row-actions wrap">
                      {i.role !== 'primary' && i.status === 'healthy' && !i.fenced && !diverged.has(i.name) && (
                        <ActionButton small access={access?.switchover} onClick={() => onSwitchover(i.name)}>
                          Promote…
                        </ActionButton>
                      )}
                      <ActionButton small access={i.role === 'primary' ? access?.restartPrimary : access?.restartPod} onClick={() => onRestart(i.name)}>
                        Restart…
                      </ActionButton>
                      <ActionButton small access={access?.lifecycle} onClick={() => onFence(i.name)}>
                        {i.fenced ? 'Unfence…' : 'Fence…'}
                      </ActionButton>
                      <ActionButton small danger access={access?.destroyInstance} onClick={() => onDestroy(i.name)}>
                        Destroy…
                      </ActionButton>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
        <section className="card">
          <h2>Connect</h2>
          <dl className="kv">
            <dt>Read-write</dt>
            <dd className="mono">{fqdn(d.services.rw)}</dd>
            <dt>Read-only</dt>
            <dd className="mono">{fqdn(d.services.ro)}</dd>
            <dt>Any instance</dt>
            <dd className="mono">{fqdn(d.services.r)}</dd>
            <dt>App credentials</dt>
            <dd>
              Secret <code>{d.appSecret}</code>{' '}
              <ActionButton small access={access?.appCredentials} onClick={onCredentials}>
                Show…
              </ActionButton>
            </dd>
            <dt>Backups</dt>
            <dd>{d.backup}</dd>
          </dl>
        </section>
      </div>

      <ReplicationCard d={d} access={access} onDestroy={onDestroy} />

      {d.support && <SupportCard r={d.support} />}

      <section className="card">
        <h2>Conditions</h2>
        {d.conditions.length === 0 ? (
          <Empty>No conditions reported.</Empty>
        ) : (
          <table className="table compact">
            <thead>
              <tr>
                <th>Type</th>
                <th>Status</th>
                <th>Reason</th>
                <th>Message</th>
                <th>Changed</th>
              </tr>
            </thead>
            <tbody>
              {d.conditions.map((c) => (
                <tr key={c.type}>
                  <td>{c.type}</td>
                  <td>
                    <Status value={c.status} />
                  </td>
                  <td>{c.reason || '–'}</td>
                  <td className="wrap">{c.message || '–'}</td>
                  <td title={when(c.changed)}>{ago(c.changed)} ago</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="card">
        <h2>Recent events</h2>
        {d.eventsError && <Alert kind="warn">{d.eventsError}</Alert>}
        {d.events.length === 0 ? (
          <Empty>No recent events for this cluster or its pods.</Empty>
        ) : (
          <table className="table compact">
            <thead>
              <tr>
                <th>When</th>
                <th>Type</th>
                <th>Object</th>
                <th>Reason</th>
                <th>Message</th>
              </tr>
            </thead>
            <tbody>
              {d.events.map((e, i) => (
                <tr key={i} className={e.type === 'Warning' ? 'row-warn' : ''}>
                  <td title={when(e.last)}>
                    {ago(e.last)} ago{e.count > 1 ? ` (×${e.count})` : ''}
                  </td>
                  <td>{e.type}</td>
                  <td className="mono">{e.object}</td>
                  <td>{e.reason}</td>
                  <td className="wrap">{e.message}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </>
  )
}

function expiresIn(iso: string): string {
  const left = Date.parse(iso) - Date.now()
  return left <= 0 ? 'expired' : `in ${duration(left)}`
}

function SupportCard({ r }: { r: SupportReport }) {
  const op = r.operator
  return (
    <section className="card">
      <h2>
        Versions and certificates <SupportBadge report={r} />
      </h2>
      <dl className="kv">
        <dt>PostgreSQL</dt>
        <dd>
          <SupportBadge report={{ ...r, level: r.postgres.level }} /> {r.postgres.text}
        </dd>
        <dt>Operator</dt>
        <dd>
          {op ? (
            <>
              <SupportBadge report={{ ...r, level: op.status.level }} /> {op.status.text}
              {op.name ? (
                <span className="muted">
                  {' '}
                  (Deployment {op.namespace}/{op.name})
                </span>
              ) : op.source ? (
                <span className="muted"> (from {op.source})</span>
              ) : null}
              {op.error && <div className="sub">{op.error}</div>}
            </>
          ) : (
            '–'
          )}
        </dd>
        {r.plugins.length > 0 && (
          <>
            <dt>Plugins</dt>
            <dd>{r.plugins.map((p) => `${p.name} ${p.version}`).join(', ')}</dd>
          </>
        )}
      </dl>
      {r.certificates.length === 0 ? (
        <Empty>The operator has not reported certificate expiry yet.</Empty>
      ) : (
        <table className="table compact">
          <thead>
            <tr>
              <th>Secret</th>
              <th>Used for</th>
              <th>Expires</th>
              <th>Renewed by</th>
              <th>State</th>
            </tr>
          </thead>
          <tbody>
            {r.certificates.map((c) => (
              <tr key={c.secret} className={c.level === 'critical' || c.level === 'warning' ? 'row-warn' : ''}>
                <td className="mono">{c.secret}</td>
                <td>{c.purpose}</td>
                <td title={c.expires ? when(c.expires) : undefined}>{c.expires ? when(c.expires) : '–'}</td>
                <td>{c.managed ? 'the operator' : <strong>you</strong>}</td>
                <td title={c.text}>
                  <SupportBadge report={{ ...r, level: c.level }} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <p className="sub">Release dates are built into cnpg-admin; a version newer than its table shows as unknown.</p>
    </section>
  )
}

function Stat({ label, value, mono, warn, title }: { label: string; value: string; mono?: boolean; warn?: boolean; title?: string }) {
  return (
    <div className={`stat ${warn ? 'stat-warn' : ''}`} title={title ?? value}>
      <div className="stat-l">{label}</div>
      <div className={`stat-v ${mono ? 'mono' : ''}`}>{value}</div>
    </div>
  )
}

function Backups({
  base,
  canRestore,
  access,
  onPlanned,
  bump,
  onRestore,
}: {
  base: string
  canRestore?: Access[string]
  access?: Access
  onPlanned: (p: Plan) => void
  bump: number
  onRestore: (backup: string) => void
}) {
  const list = useLoad(() => api<Backup[]>(`${base}/backups`), `${base}#${bump}`, REFRESH_MS)
  const [error, setError] = useState<string>()
  const fail = (e: unknown) => setError(errorText(e))
  if (list.error && !list.data) return <Alert>{list.error}</Alert>
  if (!list.data)
    return (
      <Empty>
        <Spinner /> Loading backups…
      </Empty>
    )
  if (list.data.length === 0) return <Empty>No Backup resources for this cluster.</Empty>
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Backups</h2>
          <p className="muted">Deleting a Barman Cloud Backup removes only the record; the data stays in the object store until retention removes it.</p>
        </div>
        <DeleteBackupsButton base={base} access={access} failed={failedCount(list.data)} onPlanned={onPlanned} onError={fail} />
      </div>
      {error && <Alert>{error}</Alert>}
      <table className="table">
        <thead>
          <tr>
            <th>Backup</th>
            <th>Method</th>
            <th>Phase</th>
            <th>Started</th>
            <th>Finished</th>
            <th>Backup ID</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {list.data.map((b) => (
            <tr key={b.name}>
              <td className="mono">{b.name}</td>
              <td>
                {b.method}
                {b.plugin && <div className="sub">{b.plugin}</div>}
              </td>
              <td>
                <Status value={b.phase || 'pending'} />
                {b.error && <div className="sub error-text">{b.error}</div>}
              </td>
              <td title={when(b.started)}>{b.started ? `${ago(b.started)} ago` : '–'}</td>
              <td title={when(b.stopped)}>{b.stopped ? `${ago(b.stopped)} ago` : '–'}</td>
              <td className="mono">{b.backupID || '–'}</td>
              <td className="right">
                <span className="row-actions">
                  {b.phase === 'completed' && (
                    <ActionButton small access={canRestore} onClick={() => onRestore(b.name)}>
                      Restore…
                    </ActionButton>
                  )}
                  <ActionButton small danger access={access?.deleteBackup} onClick={() => planBackupDelete(base, { names: [b.name] }).then(onPlanned, fail)}>
                    Delete…
                  </ActionButton>
                </span>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}

function Databases({
  base,
  access,
  bump,
  onCreate,
  onDrop,
  onPermissions,
}: {
  base: string
  access?: Access
  bump: number
  onCreate: () => void
  onDrop: (db: Database) => void
  onPermissions: (db: Database) => void
}) {
  const list = useLoad(() => api<Database[]>(`${base}/databases`), `${base}#${bump}`, REFRESH_MS)
  return (
    <section className="card">
      <div className="card-head">
        <p className="muted">
          Databases declared as CNPG <code>Database</code> resources. The operator creates and drops them; cnpg-admin never
          writes to PostgreSQL. The Inspect tab shows every database PostgreSQL has, including unmanaged ones, and drift.
        </p>
        <ActionButton access={access?.createDatabase} onClick={onCreate}>
          New database…
        </ActionButton>
      </div>
      {list.error && <Alert>{list.error}</Alert>}
      {!list.data ? (
        !list.error && (
          <Empty>
            <Spinner /> Loading databases…
          </Empty>
        )
      ) : list.data.length === 0 ? (
        <Empty>No Database resources for this cluster.</Empty>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>Database</th>
              <th>Owner</th>
              <th>Status</th>
              <th>Extensions</th>
              <th>On delete</th>
              <th>Resource</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {list.data.map((db) => (
              <tr key={db.resource}>
                <td>
                  <strong>{db.name}</strong>
                </td>
                <td>{db.owner}</td>
                <td>
                  <Status value={db.ensure === 'absent' ? `absent/${db.status}` : db.status} />
                  {db.message && <div className="sub">{db.message}</div>}
                </td>
                <td>{db.extensions?.join(', ') || '–'}</td>
                <td>{db.reclaimPolicy}</td>
                <td className="mono">{db.resource}</td>
                <td className="right row-actions">
                  <ActionButton small access={access?.editDatabase} onClick={() => onPermissions(db)}>
                    Permissions…
                  </ActionButton>
                  <ActionButton small danger access={access?.dropDatabase} onClick={() => onDrop(db)}>
                    Drop…
                  </ActionButton>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}

function Roles({
  base,
  access,
  bump,
  onCreate,
  onDrop,
}: {
  base: string
  access?: Access
  bump: number
  onCreate: () => void
  onDrop: (role: Role) => void
}) {
  const list = useLoad(() => api<Role[]>(`${base}/roles`), `${base}#${bump}`, REFRESH_MS)
  return (
    <section className="card">
      <div className="card-head">
        <p className="muted">
          Roles managed by the operator, as <code>DatabaseRole</code> resources or in the cluster's <code>spec.managed.roles</code>.
        </p>
        <ActionButton access={access?.createRole} onClick={onCreate}>
          New role…
        </ActionButton>
      </div>
      {list.error && <Alert>{list.error}</Alert>}
      {!list.data ? (
        !list.error && (
          <Empty>
            <Spinner /> Loading roles…
          </Empty>
        )
      ) : list.data.length === 0 ? (
        <Empty>No managed roles on this cluster.</Empty>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>Role</th>
              <th>Attributes</th>
              <th>Member of</th>
              <th>Password</th>
              <th>Status</th>
              <th>Managed in</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {list.data.map((r) => (
              <tr key={`${r.via}/${r.name}`}>
                <td>
                  <strong>{r.name}</strong>
                </td>
                <td>{r.attributes.join(' ') || '–'}</td>
                <td>{r.inRoles?.join(', ') || '–'}</td>
                <td className="wrap">{r.password}</td>
                <td>
                  <Status value={r.ensure === 'absent' ? `absent/${r.status}` : r.status} />
                  {r.message && <div className="sub">{r.message}</div>}
                </td>
                <td>
                  {r.via}
                  {r.resource && <div className="sub mono">{r.resource}</div>}
                </td>
                <td className="right">
                  <ActionButton
                    small
                    danger
                    access={r.resource ? access?.dropRole : access?.editCluster}
                    onClick={() => onDrop(r)}
                  >
                    Drop…
                  </ActionButton>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}
