// CloudNativePG custom resources as Headlamp KubeObject classes. Only the
// fields the views read are typed; everything else stays in jsonData.

import { KubeObject, KubeObjectInterface } from '@kinvolk/headlamp-plugin/lib/k8s/cluster';

export const GROUP = 'postgresql.cnpg.io';
export const VERSION = `${GROUP}/v1`;
export const BASE = '/cnpg';

export interface Condition {
  type: string;
  status: string;
  reason?: string;
  message?: string;
  lastTransitionTime?: string;
}

export interface CNPGCluster extends KubeObjectInterface {
  spec: {
    instances?: number;
    imageName?: string;
    imageCatalogRef?: { kind?: string; name: string; major: number };
    storage?: { size?: string; storageClass?: string };
    walStorage?: { size?: string };
    replica?: { enabled?: boolean; source?: string; primary?: string };
    plugins?: { name: string; enabled?: boolean; parameters?: Record<string, string> }[];
    backup?: { barmanObjectStore?: { destinationPath?: string } };
    hibernation?: unknown;
  };
  status?: {
    phase?: string;
    phaseReason?: string;
    instances?: number;
    readyInstances?: number;
    currentPrimary?: string;
    targetPrimary?: string;
    image?: string;
    instancesStatus?: Record<string, string[]>;
    instanceNames?: string[];
    firstRecoverabilityPoint?: string;
    lastSuccessfulBackup?: string;
    lastFailedBackup?: string;
    conditions?: Condition[];
    certificates?: { expirations?: Record<string, string> };
  };
}

export class Cluster extends KubeObject<CNPGCluster> {
  static kind = 'Cluster';
  static apiName = 'clusters';
  static apiVersion = VERSION;
  static isNamespaced = true;

  static get detailsRoute() {
    return `${BASE}/clusters/:namespace/:name`;
  }

  get spec() {
    return this.jsonData.spec;
  }

  get status() {
    return this.jsonData.status;
  }
}

export interface CNPGBackup extends KubeObjectInterface {
  spec: {
    cluster: { name: string };
    method?: string;
    target?: string;
    online?: boolean;
    pluginConfiguration?: { name: string };
  };
  status?: {
    phase?: string;
    method?: string;
    startedAt?: string;
    stoppedAt?: string;
    backupId?: string;
    error?: string;
    instanceID?: { podName?: string };
  };
}

export class Backup extends KubeObject<CNPGBackup> {
  static kind = 'Backup';
  static apiName = 'backups';
  static apiVersion = VERSION;
  static isNamespaced = true;

  static get detailsRoute() {
    return `${BASE}/backups/:namespace/:name`;
  }

  get spec() {
    return this.jsonData.spec;
  }

  get status() {
    return this.jsonData.status;
  }
}

export interface CNPGScheduledBackup extends KubeObjectInterface {
  spec: {
    cluster: { name: string };
    schedule: string;
    method?: string;
    suspend?: boolean;
    immediate?: boolean;
  };
  status?: { lastScheduleTime?: string; nextScheduleTime?: string; lastCheckTime?: string };
}

export class ScheduledBackup extends KubeObject<CNPGScheduledBackup> {
  static kind = 'ScheduledBackup';
  static apiName = 'scheduledbackups';
  static apiVersion = VERSION;
  static isNamespaced = true;

  static get detailsRoute() {
    return `${BASE}/scheduledbackups/:namespace/:name`;
  }

  get spec() {
    return this.jsonData.spec;
  }

  get status() {
    return this.jsonData.status;
  }
}

export interface CNPGPooler extends KubeObjectInterface {
  spec: {
    cluster: { name: string };
    type?: string;
    instances?: number;
    pgbouncer?: { poolMode?: string; paused?: boolean };
  };
  status?: { instances?: number };
}

export class Pooler extends KubeObject<CNPGPooler> {
  static kind = 'Pooler';
  static apiName = 'poolers';
  static apiVersion = VERSION;
  static isNamespaced = true;

  static get detailsRoute() {
    return `${BASE}/poolers/:namespace/:name`;
  }

  get spec() {
    return this.jsonData.spec;
  }

  get status() {
    return this.jsonData.status;
  }
}
