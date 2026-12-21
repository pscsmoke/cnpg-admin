import { describe, expect, it } from 'vitest';
import type { CNPGBackup, CNPGCluster } from './resources';
import { adminLink, backupLevel, clusterHealth, duration, instances, lastBackup } from './status';

function cluster(
  phase: string,
  want: number,
  ready: number,
  extra: Partial<CNPGCluster> = {}
): CNPGCluster {
  return {
    apiVersion: 'postgresql.cnpg.io/v1',
    kind: 'Cluster',
    metadata: { name: 'pg', namespace: 'db', uid: '1', creationTimestamp: '' },
    spec: { instances: want },
    status: { phase, readyInstances: ready },
    ...extra,
  } as CNPGCluster;
}

function backup(name: string, cl: string, phase: string, stoppedAt?: string): CNPGBackup {
  return {
    apiVersion: 'postgresql.cnpg.io/v1',
    kind: 'Backup',
    metadata: { name, namespace: 'db', uid: name, creationTimestamp: '' },
    spec: { cluster: { name: cl } },
    status: { phase, stoppedAt },
  } as CNPGBackup;
}

describe('clusterHealth', () => {
  it('is healthy when every instance is ready', () => {
    expect(clusterHealth(cluster('Cluster in healthy state', 3, 3))).toEqual({
      level: 'success',
      text: 'Healthy',
    });
  });
  it('warns when instances are missing', () => {
    expect(clusterHealth(cluster('Cluster in healthy state', 3, 2)).level).toBe('warning');
  });
  it('fails on unrecoverable phases', () => {
    expect(clusterHealth(cluster('Unable to create required cluster objects', 3, 0)).level).toBe(
      'warning'
    );
    expect(
      clusterHealth(
        cluster('Cluster cannot proceed to reconciliation due to an unrecoverable error', 3, 0)
      ).level
    ).toBe('error');
  });
  it('shows hibernation', () => {
    const c = cluster('Cluster in healthy state', 3, 0);
    c.metadata.annotations = { 'cnpg.io/hibernation': 'on' };
    expect(clusterHealth(c).text).toBe('Hibernated');
  });
});

describe('instances', () => {
  it('puts the primary first', () => {
    const c = cluster('Cluster in healthy state', 3, 3);
    c.status!.currentPrimary = 'pg-2';
    c.status!.instancesStatus = { healthy: ['pg-1', 'pg-2'], failed: ['pg-3'] };
    expect(instances(c)).toEqual([
      { name: 'pg-2', role: 'primary', state: 'healthy' },
      { name: 'pg-1', role: 'replica', state: 'healthy' },
      { name: 'pg-3', role: 'replica', state: 'failed' },
    ]);
  });
});

describe('backups', () => {
  it('maps phases to levels', () => {
    expect(backupLevel(backup('a', 'pg', 'completed'))).toBe('success');
    expect(backupLevel(backup('a', 'pg', 'failed'))).toBe('error');
    expect(backupLevel(backup('a', 'pg', 'running'))).toBe('warning');
  });
  it('finds the newest completed backup of a cluster', () => {
    const now = Date.parse('2026-12-21T12:00:00Z');
    const items = [
      backup('old', 'pg', 'completed', '2026-12-19T00:00:00Z'),
      backup('new', 'pg', 'completed', '2026-12-21T00:00:00Z'),
      backup('failed', 'pg', 'failed', '2026-12-21T11:00:00Z'),
      backup('other', 'other', 'completed', '2026-12-21T11:30:00Z'),
    ];
    const r = lastBackup(items, 'pg', now);
    expect(r.backup?.metadata.name).toBe('new');
    expect(r.stale).toBe(false);
    expect(lastBackup(items.slice(0, 1), 'pg', now).stale).toBe(true);
    expect(lastBackup([], 'pg', now)).toEqual({ backup: undefined, stale: true });
  });
  it('formats durations', () => {
    expect(duration('2026-12-21T00:00:00Z', '2026-12-21T00:01:05Z')).toBe('1m 5s');
    expect(duration('2026-12-21T00:00:00Z', '2026-12-21T02:30:00Z')).toBe('2h 30m');
    expect(duration(undefined, '2026-12-21T00:00:00Z')).toBe('');
  });
});

describe('adminLink', () => {
  it('builds a cluster page link', () => {
    expect(adminLink('http://127.0.0.1:8484/', 'kind-dev', 'db', 'pg', 'backups')).toBe(
      'http://127.0.0.1:8484/#/cluster/kind-dev/db/pg/backups'
    );
  });
});
