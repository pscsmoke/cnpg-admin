import { K8s } from '@kinvolk/headlamp-plugin/lib';
import { Link, StatusLabel } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { Link as MuiLink } from '@mui/material';
import { useSettings } from '../settings';
import { Health } from '../status';
import { adminLink } from '../status';

export function HealthLabel({ health }: { health: Health }) {
  return <StatusLabel status={health.level}>{health.text}</StatusLabel>;
}

// Link to the CNPG Cluster a Backup, ScheduledBackup or Pooler belongs to.
export function ClusterRef({ name, namespace }: { name?: string; namespace?: string }) {
  if (!name || !namespace) return null;
  return (
    <Link routeName="cnpgCluster" params={{ name, namespace }}>
      {name}
    </Link>
  );
}

// "Open in cnpg-admin" link, shown only when the address is configured.
export function AdminLink(props: {
  namespace: string;
  name: string;
  tab?: string;
  label?: string;
}) {
  const { adminURL } = useSettings();
  const cluster = K8s.useCluster();
  if (!adminURL || !cluster) return null;
  return (
    <MuiLink
      href={adminLink(adminURL, cluster, props.namespace, props.name, props.tab)}
      target="_blank"
      rel="noopener noreferrer"
    >
      {props.label ?? 'Open in cnpg-admin'}
    </MuiLink>
  );
}

export function useCNPGInstalled(): boolean | null {
  const [crd, error] = K8s.ResourceClasses.CustomResourceDefinition.useGet(
    'clusters.postgresql.cnpg.io'
  );
  if (crd) return true;
  if (error) return false;
  return null;
}

export function NotInstalled() {
  return (
    <p>
      CloudNativePG does not look installed in this cluster: the clusters.postgresql.cnpg.io custom
      resource definition was not found.
    </p>
  );
}
