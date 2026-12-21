// Plugin settings: where cnpg-admin's web UI runs, so the cluster page can
// link to the operations Headlamp does not have (restore, switchover,
// config edits with a diff, tuning advice and so on).

import { ConfigStore } from '@kinvolk/headlamp-plugin/lib';
import { TextField } from '@mui/material';

export interface Settings {
  adminURL?: string;
}

export const PLUGIN = 'headlamp-cnpg-admin';

export const store = new ConfigStore<Settings>(PLUGIN);

export function useSettings(): Settings {
  const use = store.useConfig();
  return use() ?? {};
}

export function SettingsForm(props: {
  data?: { [key: string]: any };
  onDataChange?: (data: { [key: string]: any }) => void;
}) {
  const { data, onDataChange } = props;
  return (
    <TextField
      label="cnpg-admin web UI address"
      helperText="For example http://127.0.0.1:8484 (cnpg-admin serve). Leave empty to hide the links."
      value={data?.adminURL ?? ''}
      onChange={e => onDataChange?.({ ...data, adminURL: e.target.value.trim() })}
      variant="outlined"
      fullWidth
    />
  );
}
