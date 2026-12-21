// Headlamp plugin for CloudNativePG. Read-only views of clusters, backups,
// scheduled backups and poolers, with links into cnpg-admin for the
// operations (restore, switchover, config edits and so on).

import {
  registerPluginSettings,
  registerRoute,
  registerSidebarEntry,
} from '@kinvolk/headlamp-plugin/lib';
import {
  BackupDetail,
  ClusterDetail,
  PoolerDetail,
  ScheduledBackupDetail,
} from './components/Details';
import { BackupsList, ClustersList, PoolersList, ScheduledBackupsList } from './components/Lists';
import { BASE } from './resources';
import { PLUGIN, SettingsForm } from './settings';

const SIDEBAR = 'cnpg';

registerSidebarEntry({
  parent: null,
  name: SIDEBAR,
  label: 'CloudNativePG',
  url: `${BASE}/clusters`,
  icon: 'mdi:elephant',
});

const pages: {
  path: string;
  label: string;
  route: string;
  List: () => JSX.Element;
  Detail: () => JSX.Element;
}[] = [
  {
    path: 'clusters',
    label: 'Clusters',
    route: 'cnpgCluster',
    List: ClustersList,
    Detail: ClusterDetail,
  },
  {
    path: 'backups',
    label: 'Backups',
    route: 'cnpgBackup',
    List: BackupsList,
    Detail: BackupDetail,
  },
  {
    path: 'scheduledbackups',
    label: 'Scheduled backups',
    route: 'cnpgScheduledBackup',
    List: ScheduledBackupsList,
    Detail: ScheduledBackupDetail,
  },
  {
    path: 'poolers',
    label: 'Poolers',
    route: 'cnpgPooler',
    List: PoolersList,
    Detail: PoolerDetail,
  },
];

for (const p of pages) {
  const sidebar = `${SIDEBAR}-${p.path}`;
  registerSidebarEntry({
    parent: SIDEBAR,
    name: sidebar,
    label: p.label,
    url: `${BASE}/${p.path}`,
  });
  registerRoute({
    path: `${BASE}/${p.path}`,
    sidebar,
    name: `${p.route}s`,
    exact: true,
    component: () => <p.List />,
  });
  registerRoute({
    path: `${BASE}/${p.path}/:namespace/:name`,
    sidebar,
    name: p.route,
    exact: true,
    component: () => <p.Detail />,
  });
}

registerPluginSettings(PLUGIN, SettingsForm, true);
