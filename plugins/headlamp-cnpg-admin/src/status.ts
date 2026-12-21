// Pure helpers that turn CNPG status into labels. Kept free of React and
// Headlamp imports so they can be unit tested.

import type { CNPGBackup, CNPGCluster, CNPGScheduledBackup } from './resources';

export type Level = 'success' | 'warning' | 'error' | '';

export interface Health {
  level: Level;
  text: string;
}

// Mirrors cnpg-admin's fleet view: healthy when the operator reports
// "Cluster in healthy state" with every instance ready; failing for phases
// that need a person; degraded otherwise.
export function clusterHealth(c: CNPGCluster): Health {
  const phase = c.status?.phase ?? '';
  const want = c.spec?.instances ?? 0;
  const ready = c.status?.readyInstances ?? 0;
  if (c.metadata?.annotations?.['cnpg.io/hibernation'] === 'on') {
    return { level: '', text: 'Hibernated' };
  }
  if (!phase) return { level: '', text: 'Unknown' };
  if (/unrecoverable|failed|error/i.test(phase)) return { level: 'error', text: phase };
  if (phase === 'Cluster in healthy state') {
    if (want > 0 && ready < want) return { level: 'warning', text: `${ready}/${want} ready` };
    return { level: 'success', text: 'Healthy' };
  }
  return { level: 'warning', text: phase };
}

export function backupLevel(b: CNPGBackup): Level {
  switch (b.status?.phase) {
    case 'completed':
      return 'success';
    case 'failed':
      return 'error';
    case undefined:
    case '':
      return '';
    default:
      return 'warning';
  }
}

export function backupMethod(b: CNPGBackup): string {
  const m = b.status?.method || b.spec?.method || 'barmanObjectStore';
  if (m === 'plugin' && b.spec?.pluginConfiguration?.name) {
    return `plugin (${b.spec.pluginConfiguration.name})`;
  }
  return m;
}

export function duration(from?: string, to?: string): string {
  if (!from || !to) return '';
  const s = Math.round((Date.parse(to) - Date.parse(from)) / 1000);
  if (!Number.isFinite(s) || s < 0) return '';
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`;
  return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
}

// The last backup of a cluster, newest by start time, and whether it is
// older than maxAgeHours (the same default threshold as cnpg-admin's
// backup health: 26h, a daily schedule plus slack).
export function lastBackup(
  items: CNPGBackup[],
  cluster: string,
  now = Date.now(),
  maxAgeHours = 26
): { backup?: CNPGBackup; stale: boolean } {
  const mine = items
    .filter(b => b.spec?.cluster?.name === cluster && b.status?.phase === 'completed')
    .sort((a, b) => Date.parse(b.status?.stoppedAt ?? '') - Date.parse(a.status?.stoppedAt ?? ''));
  const backup = mine[0];
  if (!backup?.status?.stoppedAt) return { backup, stale: true };
  return { backup, stale: now - Date.parse(backup.status.stoppedAt) > maxAgeHours * 3600_000 };
}

export function scheduleState(s: CNPGScheduledBackup): Health {
  if (s.spec?.suspend) return { level: 'warning', text: 'Suspended' };
  return { level: 'success', text: 'Active' };
}

// Instance roles from the cluster status: the current primary, then
// replicas, each with the state the operator reported.
export interface Instance {
  name: string;
  role: 'primary' | 'replica';
  state: string;
}

export function instances(c: CNPGCluster): Instance[] {
  const primary = c.status?.currentPrimary;
  const byState = c.status?.instancesStatus ?? {};
  const state = new Map<string, string>();
  for (const [s, names] of Object.entries(byState)) for (const n of names) state.set(n, s);
  const names = c.status?.instanceNames ?? [...state.keys()];
  return [...names]
    .sort((a, b) => (a === primary ? -1 : b === primary ? 1 : a.localeCompare(b)))
    .map(name => ({
      name,
      role: name === primary ? 'primary' : 'replica',
      state: state.get(name) ?? 'unknown',
    }));
}

// Link into cnpg-admin's web UI. Headlamp names clusters after kubeconfig
// contexts, so the Headlamp cluster is passed as the context.
export function adminLink(
  base: string,
  context: string,
  namespace: string,
  name: string,
  tab?: string
): string {
  const seg = [context, namespace, name].map(encodeURIComponent).join('/');
  return `${base.replace(/\/+$/, '')}/#/cluster/${seg}${tab ? '/' + tab : ''}`;
}
