import {
  DateLabel,
  DetailsGrid,
  NameValueTable,
  SectionBox,
  SimpleTable,
  StatusLabel,
} from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { useParams } from 'react-router-dom';
import { Backup, Cluster, Pooler, ScheduledBackup } from '../resources';
import {
  backupLevel,
  backupMethod,
  clusterHealth,
  duration,
  instances,
  lastBackup,
  scheduleState,
} from '../status';
import { AdminLink, ClusterRef, HealthLabel } from './common';

function useNamed() {
  return useParams<{ namespace: string; name: string }>();
}

function Conditions({
  items,
}: {
  items?: { type: string; status: string; reason?: string; message?: string }[];
}) {
  return (
    <SimpleTable
      data={items ?? []}
      emptyMessage="No conditions reported."
      columns={[
        { label: 'Type', getter: c => c.type },
        {
          label: 'Status',
          getter: c => (
            <StatusLabel status={c.status === 'True' ? 'success' : 'warning'}>
              {c.status}
            </StatusLabel>
          ),
        },
        { label: 'Reason', getter: c => c.reason ?? '' },
        { label: 'Message', getter: c => c.message ?? '' },
      ]}
    />
  );
}

function ClusterBackups({ namespace, name }: { namespace: string; name: string }) {
  const [items] = Backup.useList({ namespace });
  const mine = (items ?? [])
    .filter(b => b.spec?.cluster?.name === name)
    .sort((a, b) =>
      (b.metadata.creationTimestamp ?? '').localeCompare(a.metadata.creationTimestamp ?? '')
    );
  return (
    <SimpleTable
      data={mine}
      emptyMessage="No Backup objects for this cluster."
      rowsPerPage={[5, 10, 25]}
      columns={[
        { label: 'Name', getter: b => b.metadata.name },
        {
          label: 'Phase',
          getter: b => (
            <StatusLabel status={backupLevel(b.jsonData)}>
              {b.status?.phase ?? 'pending'}
            </StatusLabel>
          ),
        },
        { label: 'Method', getter: b => backupMethod(b.jsonData) },
        {
          label: 'Started',
          getter: b =>
            b.status?.startedAt ? <DateLabel date={b.status.startedAt} format="mini" /> : '',
        },
        { label: 'Took', getter: b => duration(b.status?.startedAt, b.status?.stoppedAt) },
      ]}
    />
  );
}

function ClusterPoolers({ namespace, name }: { namespace: string; name: string }) {
  const [items] = Pooler.useList({ namespace });
  const mine = (items ?? []).filter(p => p.spec?.cluster?.name === name);
  return (
    <SimpleTable
      data={mine}
      emptyMessage="No poolers for this cluster."
      columns={[
        { label: 'Name', getter: p => p.metadata.name },
        { label: 'Type', getter: p => p.spec?.type ?? 'rw' },
        { label: 'Pool mode', getter: p => p.spec?.pgbouncer?.poolMode ?? 'session' },
        {
          label: 'Instances',
          getter: p => `${p.status?.instances ?? 0}/${p.spec?.instances ?? 1}`,
        },
      ]}
    />
  );
}

function BackupSummary({ namespace, name }: { namespace: string; name: string }) {
  const [items] = Backup.useList({ namespace });
  if (!items) return null;
  const { backup, stale } = lastBackup(
    items.map(b => b.jsonData),
    name
  );
  if (!backup) return <StatusLabel status="warning">No completed backup</StatusLabel>;
  return (
    <>
      <StatusLabel status={stale ? 'warning' : 'success'}>{stale ? 'Stale' : 'Recent'}</StatusLabel>{' '}
      <DateLabel date={backup.status!.stoppedAt!} />
    </>
  );
}

export function ClusterDetail() {
  const { namespace, name } = useNamed();
  return (
    <DetailsGrid
      resourceType={Cluster}
      name={name}
      namespace={namespace}
      withEvents
      extraInfo={c =>
        c && [
          { name: 'Status', value: <HealthLabel health={clusterHealth(c.jsonData)} /> },
          { name: 'Phase reason', value: c.status?.phaseReason, hide: !c.status?.phaseReason },
          {
            name: 'Instances',
            value: `${c.status?.readyInstances ?? 0} ready of ${c.spec?.instances ?? 0}`,
          },
          { name: 'Primary', value: c.status?.currentPrimary },
          {
            name: 'Switchover in progress',
            value: `to ${c.status?.targetPrimary}`,
            hide: !c.status?.targetPrimary || c.status?.targetPrimary === c.status?.currentPrimary,
          },
          { name: 'Image', value: c.status?.image ?? c.spec?.imageName },
          {
            name: 'Storage',
            value: [
              c.spec?.storage?.size,
              c.spec?.walStorage?.size && `WAL ${c.spec.walStorage.size}`,
            ]
              .filter(Boolean)
              .join(', '),
          },
          {
            name: 'Replica cluster',
            value: c.spec?.replica?.enabled ? `yes, from ${c.spec.replica.source}` : 'no',
          },
          { name: 'Last backup', value: <BackupSummary namespace={namespace} name={name} /> },
          {
            name: 'Recoverable from',
            value: c.status?.firstRecoverabilityPoint && (
              <DateLabel date={c.status.firstRecoverabilityPoint} />
            ),
            hide: !c.status?.firstRecoverabilityPoint,
          },
          { name: 'cnpg-admin', value: <AdminLink namespace={namespace} name={name} /> },
        ]
      }
      extraSections={c =>
        c && [
          {
            id: 'cnpg-instances',
            section: (
              <SectionBox title="Instances">
                <SimpleTable
                  data={instances(c.jsonData)}
                  emptyMessage="The operator has not reported instances yet."
                  columns={[
                    { label: 'Pod', getter: i => i.name },
                    { label: 'Role', getter: i => i.role },
                    {
                      label: 'State',
                      getter: i => (
                        <StatusLabel status={i.state === 'healthy' ? 'success' : 'warning'}>
                          {i.state}
                        </StatusLabel>
                      ),
                    },
                  ]}
                />
              </SectionBox>
            ),
          },
          {
            id: 'cnpg-backups',
            section: (
              <SectionBox title="Backups">
                <ClusterBackups namespace={namespace} name={name} />
              </SectionBox>
            ),
          },
          {
            id: 'cnpg-poolers',
            section: (
              <SectionBox title="Poolers">
                <ClusterPoolers namespace={namespace} name={name} />
              </SectionBox>
            ),
          },
          {
            id: 'cnpg-conditions',
            section: (
              <SectionBox title="Conditions">
                <Conditions items={c.status?.conditions} />
              </SectionBox>
            ),
          },
        ]
      }
    />
  );
}

export function BackupDetail() {
  const { namespace, name } = useNamed();
  return (
    <DetailsGrid
      resourceType={Backup}
      name={name}
      namespace={namespace}
      withEvents
      extraInfo={b =>
        b && [
          {
            name: 'Cluster',
            value: <ClusterRef name={b.spec?.cluster?.name} namespace={namespace} />,
          },
          {
            name: 'Phase',
            value: (
              <StatusLabel status={backupLevel(b.jsonData)}>
                {b.status?.phase ?? 'pending'}
              </StatusLabel>
            ),
          },
          { name: 'Method', value: backupMethod(b.jsonData) },
          { name: 'Target', value: b.spec?.target, hide: !b.spec?.target },
          {
            name: 'Taken from',
            value: b.status?.instanceID?.podName,
            hide: !b.status?.instanceID?.podName,
          },
          { name: 'Backup ID', value: b.status?.backupId, hide: !b.status?.backupId },
          {
            name: 'Started',
            value: b.status?.startedAt && <DateLabel date={b.status.startedAt} />,
          },
          { name: 'Took', value: duration(b.status?.startedAt, b.status?.stoppedAt) },
          { name: 'Error', value: b.status?.error, hide: !b.status?.error },
          {
            name: 'Restore',
            value: (
              <AdminLink
                namespace={namespace}
                name={b.spec?.cluster?.name ?? ''}
                tab="backups"
                label="Restore with cnpg-admin"
              />
            ),
          },
        ]
      }
    />
  );
}

export function ScheduledBackupDetail() {
  const { namespace, name } = useNamed();
  return (
    <DetailsGrid
      resourceType={ScheduledBackup}
      name={name}
      namespace={namespace}
      withEvents
      extraInfo={s =>
        s && [
          {
            name: 'Cluster',
            value: <ClusterRef name={s.spec?.cluster?.name} namespace={namespace} />,
          },
          { name: 'Schedule', value: s.spec?.schedule },
          { name: 'State', value: <HealthLabel health={scheduleState(s.jsonData)} /> },
          { name: 'Method', value: s.spec?.method ?? 'barmanObjectStore' },
          {
            name: 'Last run',
            value: s.status?.lastScheduleTime && <DateLabel date={s.status.lastScheduleTime} />,
          },
          {
            name: 'Next run',
            value: s.status?.nextScheduleTime && <DateLabel date={s.status.nextScheduleTime} />,
          },
        ]
      }
    />
  );
}

export function PoolerDetail() {
  const { namespace, name } = useNamed();
  return (
    <DetailsGrid
      resourceType={Pooler}
      name={name}
      namespace={namespace}
      withEvents
      extraInfo={p =>
        p && [
          {
            name: 'Cluster',
            value: <ClusterRef name={p.spec?.cluster?.name} namespace={namespace} />,
          },
          { name: 'Type', value: p.spec?.type ?? 'rw' },
          { name: 'Pool mode', value: p.spec?.pgbouncer?.poolMode ?? 'session' },
          { name: 'Instances', value: `${p.status?.instances ?? 0} of ${p.spec?.instances ?? 1}` },
          { name: 'Paused', value: p.spec?.pgbouncer?.paused ? 'yes' : 'no' },
        ]
      }
      extraSections={p =>
        p && [
          {
            id: 'cnpg-pooler-params',
            section: (
              <SectionBox title="PgBouncer parameters">
                <NameValueTable
                  rows={Object.entries(
                    ((p.jsonData.spec as any)?.pgbouncer?.parameters ?? {}) as Record<
                      string,
                      string
                    >
                  ).map(([k, v]) => ({ name: k, value: v }))}
                />
              </SectionBox>
            ),
          },
        ]
      }
    />
  );
}
