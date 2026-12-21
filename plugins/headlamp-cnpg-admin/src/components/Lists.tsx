import {
  DateLabel,
  ResourceListView,
  StatusLabel,
} from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Backup, Cluster, Pooler, ScheduledBackup } from '../resources';
import { backupLevel, backupMethod, clusterHealth, duration, scheduleState } from '../status';
import { ClusterRef, HealthLabel, NotInstalled, useCNPGInstalled } from './common';

function Guard({ children }: { children: React.ReactNode }) {
  const installed = useCNPGInstalled();
  if (installed === false) return <NotInstalled />;
  return <>{children}</>;
}

export function ClustersList() {
  return (
    <Guard>
      <ResourceListView
        title="PostgreSQL clusters"
        resourceClass={Cluster}
        columns={[
          'name',
          'namespace',
          {
            id: 'health',
            label: 'Status',
            getValue: c => clusterHealth(c.jsonData).text,
            render: c => <HealthLabel health={clusterHealth(c.jsonData)} />,
          },
          {
            id: 'instances',
            label: 'Ready',
            getValue: c => `${c.status?.readyInstances ?? 0}/${c.spec?.instances ?? 0}`,
          },
          { id: 'primary', label: 'Primary', getValue: c => c.status?.currentPrimary ?? '' },
          {
            id: 'image',
            label: 'Image',
            getValue: c =>
              c.status?.image ??
              c.spec?.imageName ??
              (c.spec?.imageCatalogRef
                ? `${c.spec.imageCatalogRef.name}:${c.spec.imageCatalogRef.major}`
                : ''),
          },
          {
            id: 'replica',
            label: 'Replica cluster',
            getValue: c => (c.spec?.replica?.enabled ? 'yes' : ''),
          },
          'age',
        ]}
      />
    </Guard>
  );
}

export function BackupsList() {
  return (
    <Guard>
      <ResourceListView
        title="Backups"
        resourceClass={Backup}
        columns={[
          'name',
          'namespace',
          {
            id: 'cluster',
            label: 'Cluster',
            getValue: b => b.spec?.cluster?.name ?? '',
            render: b => (
              <ClusterRef name={b.spec?.cluster?.name} namespace={b.metadata.namespace} />
            ),
          },
          {
            id: 'phase',
            label: 'Phase',
            getValue: b => b.status?.phase ?? '',
            render: b => (
              <StatusLabel status={backupLevel(b.jsonData)}>
                {b.status?.phase ?? 'pending'}
              </StatusLabel>
            ),
          },
          { id: 'method', label: 'Method', getValue: b => backupMethod(b.jsonData) },
          {
            id: 'took',
            label: 'Took',
            getValue: b => duration(b.status?.startedAt, b.status?.stoppedAt),
          },
          'age',
        ]}
      />
    </Guard>
  );
}

export function ScheduledBackupsList() {
  return (
    <Guard>
      <ResourceListView
        title="Scheduled backups"
        resourceClass={ScheduledBackup}
        columns={[
          'name',
          'namespace',
          {
            id: 'cluster',
            label: 'Cluster',
            getValue: s => s.spec?.cluster?.name ?? '',
            render: s => (
              <ClusterRef name={s.spec?.cluster?.name} namespace={s.metadata.namespace} />
            ),
          },
          { id: 'schedule', label: 'Schedule', getValue: s => s.spec?.schedule ?? '' },
          {
            id: 'state',
            label: 'State',
            getValue: s => scheduleState(s.jsonData).text,
            render: s => <HealthLabel health={scheduleState(s.jsonData)} />,
          },
          {
            id: 'last',
            label: 'Last run',
            getValue: s => s.status?.lastScheduleTime ?? '',
            render: s =>
              s.status?.lastScheduleTime ? (
                <DateLabel date={s.status.lastScheduleTime} format="mini" />
              ) : null,
          },
          'age',
        ]}
      />
    </Guard>
  );
}

export function PoolersList() {
  return (
    <Guard>
      <ResourceListView
        title="Poolers"
        resourceClass={Pooler}
        columns={[
          'name',
          'namespace',
          {
            id: 'cluster',
            label: 'Cluster',
            getValue: p => p.spec?.cluster?.name ?? '',
            render: p => (
              <ClusterRef name={p.spec?.cluster?.name} namespace={p.metadata.namespace} />
            ),
          },
          { id: 'type', label: 'Type', getValue: p => p.spec?.type ?? 'rw' },
          {
            id: 'mode',
            label: 'Pool mode',
            getValue: p => p.spec?.pgbouncer?.poolMode ?? 'session',
          },
          {
            id: 'instances',
            label: 'Instances',
            getValue: p => `${p.status?.instances ?? 0}/${p.spec?.instances ?? 1}`,
          },
          {
            id: 'paused',
            label: 'Paused',
            getValue: p => (p.spec?.pgbouncer?.paused ? 'yes' : ''),
          },
          'age',
        ]}
      />
    </Guard>
  );
}
