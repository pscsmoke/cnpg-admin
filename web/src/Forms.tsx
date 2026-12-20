import { useState, type FormEvent, type ReactNode } from 'react'
import { api, errorText, type Backup, type ClusterDetail, type Database, type Plan, type Role } from './api'
import { localToRFC3339, splitList, when } from './format'
import { useLoad } from './hooks'
import { Alert, Field } from './ui'

// Every form only plans: it sends the request, the server builds the change
// and has the API server dry-run it, and the plan dialog takes it from there.

export function usePlanSubmit(onPlanned: (p: Plan) => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const submit = async (path: string, body: unknown) => {
    setBusy(true)
    setError(undefined)
    try {
      onPlanned(await api<Plan>(path, { method: 'POST', body }))
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, submit }
}

export function Submit({ busy, error, label = 'Check plan', danger }: { busy: boolean; error?: string; label?: string; danger?: boolean }) {
  return (
    <>
      {error && <Alert>{error}</Alert>}
      <div className="actions">
        <span className="muted">Nothing changes until you confirm the checked plan.</span>
        <button type="submit" className={`btn ${danger ? 'btn-danger' : 'btn-primary'}`} disabled={busy}>
          {busy ? 'Checking…' : label}
        </button>
      </div>
    </>
  )
}

export function Radio<T extends string>({ name, value, current, onChange, children }: { name: string; value: T; current: T; onChange: (v: T) => void; children: ReactNode }) {
  return (
    <label className="radio">
      <input type="radio" name={name} value={value} checked={current === value} onChange={() => onChange(value)} />
      {children}
    </label>
  )
}

type Source = 'archive' | 'backup' | 'objectStore'
type TargetKind = 'latest' | 'time' | 'lsn' | 'xid' | 'name' | 'immediate'

export function RestoreForm({
  base,
  cluster,
  initialBackup,
  onPlanned,
}: {
  base: string
  cluster: ClusterDetail
  initialBackup?: string
  onPlanned: (p: Plan) => void
}) {
  const backups = useLoad(() => api<Backup[]>(`${base}/backups`), base)
  const completed = (backups.data ?? []).filter((b) => b.phase === 'completed')
  const [newName, setNewName] = useState(`${cluster.name}-restore`)
  const [source, setSource] = useState<Source>(initialBackup ? 'backup' : 'archive')
  const [backup, setBackup] = useState(initialBackup ?? '')
  const [objectStore, setObjectStore] = useState('')
  const [serverName, setServerName] = useState('')
  const [plugin, setPlugin] = useState('')
  const [target, setTarget] = useState<TargetKind>('latest')
  const [targetValue, setTargetValue] = useState('')
  const [exclusive, setExclusive] = useState(false)
  const [backupID, setBackupID] = useState('')
  const [timeline, setTimeline] = useState('')
  const [instances, setInstances] = useState('')
  const [storageSize, setStorageSize] = useState('')
  const [storageClass, setStorageClass] = useState('')
  const [image, setImage] = useState('')
  const [archiveTo, setArchiveTo] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  const chosenBackup = source === 'backup' ? backup || completed[0]?.name || '' : ''
  const needsBase = target === 'xid' || target === 'name' || target === 'immediate'

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const t: Record<string, unknown> = {}
    if (target === 'time') t.time = localToRFC3339(targetValue)
    if (target === 'lsn') t.lsn = targetValue.trim()
    if (target === 'xid') t.xid = targetValue.trim()
    if (target === 'name') t.name = targetValue.trim()
    if (target === 'immediate') t.immediate = true
    if (exclusive && (target === 'time' || target === 'lsn' || target === 'xid')) t.exclusive = true
    if (timeline.trim()) t.tli = timeline.trim()
    if (source !== 'backup' && backupID.trim()) t.backupID = backupID.trim()
    const body: Record<string, unknown> = { name: newName.trim(), target: t }
    if (source === 'backup') body.backup = chosenBackup
    if (source === 'objectStore') {
      body.objectStore = objectStore.trim()
      if (serverName.trim()) body.serverName = serverName.trim()
      if (plugin.trim()) body.plugin = plugin.trim()
    }
    if (instances.trim()) body.instances = Number(instances)
    if (storageSize.trim()) body.storageSize = storageSize.trim()
    if (storageClass.trim()) body.storageClass = storageClass.trim()
    if (image.trim()) body.imageName = image.trim()
    if (archiveTo.trim()) body.archiveTo = archiveTo.trim()
    submit(`${base}/restore/plan`, body)
  }

  return (
    <form className="form" onSubmit={onSubmit}>
      <Field label="New cluster name" hint="Must not exist yet. Restore only ever creates.">
        <input required value={newName} onChange={(e) => setNewName(e.target.value)} pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" />
      </Field>

      <fieldset>
        <legend>Restore from</legend>
        <Radio name="source" value="archive" current={source} onChange={setSource}>
          {cluster.name}'s WAL archive <span className="muted">({cluster.backup})</span>
        </Radio>
        <Radio name="source" value="backup" current={source} onChange={setSource}>
          A Backup resource
        </Radio>
        {source === 'backup' && (
          <div className="indent">
            {completed.length === 0 ? (
              <Alert kind="warn">{backups.data ? 'This cluster has no completed backups.' : 'Loading backups…'}</Alert>
            ) : (
              <select value={chosenBackup} onChange={(e) => setBackup(e.target.value)} aria-label="Backup">
                {completed.map((b) => (
                  <option key={b.name} value={b.name}>
                    {b.name} · {b.method} · finished {when(b.stopped)}
                  </option>
                ))}
              </select>
            )}
          </div>
        )}
        <Radio name="source" value="objectStore" current={source} onChange={setSource}>
          A plugin object store
        </Radio>
        {source === 'objectStore' && (
          <div className="indent row">
            <Field label="Object store">
              <input required value={objectStore} onChange={(e) => setObjectStore(e.target.value)} placeholder="ObjectStore name" />
            </Field>
            <Field label="Server name" hint="Folder in the store">
              <input value={serverName} onChange={(e) => setServerName(e.target.value)} placeholder={cluster.name} />
            </Field>
            <Field label="Plugin">
              <input value={plugin} onChange={(e) => setPlugin(e.target.value)} placeholder="barman-cloud.cloudnative-pg.io" />
            </Field>
          </div>
        )}
      </fieldset>

      <fieldset>
        <legend>Recover to</legend>
        <div className="radio-row">
          <Radio name="target" value="latest" current={target} onChange={setTarget}>
            Latest
          </Radio>
          <Radio name="target" value="time" current={target} onChange={setTarget}>
            A time
          </Radio>
          <Radio name="target" value="lsn" current={target} onChange={setTarget}>
            An LSN
          </Radio>
          <Radio name="target" value="xid" current={target} onChange={setTarget}>
            A transaction ID
          </Radio>
          <Radio name="target" value="name" current={target} onChange={setTarget}>
            A restore point
          </Radio>
          <Radio name="target" value="immediate" current={target} onChange={setTarget}>
            End of the base backup
          </Radio>
        </div>
        {target === 'time' && (
          <Field label="Time" hint={`In your browser's time zone. Earliest restorable point: ${when(cluster.firstRecoverability)}.`}>
            <input type="datetime-local" step="1" required value={targetValue} onChange={(e) => setTargetValue(e.target.value)} />
          </Field>
        )}
        {(target === 'lsn' || target === 'xid' || target === 'name') && (
          <Field label={target === 'lsn' ? 'LSN' : target === 'xid' ? 'Transaction ID' : 'Restore point name'}>
            <input
              required
              value={targetValue}
              onChange={(e) => setTargetValue(e.target.value)}
              placeholder={target === 'lsn' ? '0/3000060' : ''}
            />
          </Field>
        )}
        {(target === 'time' || target === 'lsn' || target === 'xid') && (
          <label className="check">
            <input type="checkbox" checked={exclusive} onChange={(e) => setExclusive(e.target.checked)} /> Stop just before the
            target instead of just after it
          </label>
        )}
        {needsBase && source !== 'backup' && (
          <p className="muted">This target needs a Backup resource or a backup ID below.</p>
        )}
      </fieldset>

      <details className="more">
        <summary>New cluster settings and advanced options</summary>
        <div className="row">
          <Field label="Instances" hint={`Default: ${cluster.instances}`}>
            <input type="number" min={1} value={instances} onChange={(e) => setInstances(e.target.value)} />
          </Field>
          <Field label="Storage size" hint={`Default: ${cluster.storageSize || 'source'}`}>
            <input value={storageSize} onChange={(e) => setStorageSize(e.target.value)} placeholder="50Gi" />
          </Field>
          <Field label="Storage class" hint={`Default: ${cluster.storageClass || 'source'}`}>
            <input value={storageClass} onChange={(e) => setStorageClass(e.target.value)} />
          </Field>
        </div>
        <Field label="PostgreSQL image" hint="Must match the backup's major version. Default: the source's.">
          <input value={image} onChange={(e) => setImage(e.target.value)} placeholder={cluster.image} />
        </Field>
        <Field label="Archive WAL to" hint="Object store for the new cluster's WAL. Empty leaves archiving off.">
          <input value={archiveTo} onChange={(e) => setArchiveTo(e.target.value)} />
        </Field>
        <div className="row">
          {source !== 'backup' && (
            <Field label="Base backup ID" hint="Default: chosen by the operator">
              <input value={backupID} onChange={(e) => setBackupID(e.target.value)} />
            </Field>
          )}
          <Field label="Timeline" hint="latest, current or a number">
            <input value={timeline} onChange={(e) => setTimeline(e.target.value)} />
          </Field>
        </div>
      </details>

      <Submit busy={busy} error={error} />
    </form>
  )
}

export function DatabaseCreateForm({ base, onPlanned }: { base: string; onPlanned: (p: Plan) => void }) {
  const roles = useLoad(() => api<Role[]>(`${base}/roles`), base)
  const [name, setName] = useState('')
  const [owner, setOwner] = useState('')
  const [extensions, setExtensions] = useState('')
  const [schemas, setSchemas] = useState('')
  const [reclaim, setReclaim] = useState('retain')
  const [resourceName, setResourceName] = useState('')
  const [template, setTemplate] = useState('')
  const [encoding, setEncoding] = useState('')
  const [locale, setLocale] = useState('')
  const [localeProvider, setLocaleProvider] = useState('')
  const [tablespace, setTablespace] = useState('')
  const [connLimit, setConnLimit] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const create: Record<string, unknown> = { name: name.trim(), owner: owner.trim(), reclaimPolicy: reclaim }
    const opt = (k: string, v: string) => v.trim() && (create[k] = v.trim())
    opt('resourceName', resourceName)
    opt('template', template)
    opt('encoding', encoding)
    opt('locale', locale)
    opt('localeProvider', localeProvider)
    opt('tablespace', tablespace)
    if (connLimit.trim()) create.connectionLimit = Number(connLimit)
    if (splitList(extensions).length) create.extensions = splitList(extensions)
    if (splitList(schemas).length) create.schemas = splitList(schemas)
    submit(`${base}/databases/plan`, { action: 'create', create })
  }

  return (
    <form className="form" onSubmit={onSubmit}>
      <div className="row">
        <Field label="Database name">
          <input required value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Owner" hint="A role on this cluster">
          <input required list="role-names" value={owner} onChange={(e) => setOwner(e.target.value)} />
          <datalist id="role-names">
            {(roles.data ?? []).map((r) => (
              <option key={r.name} value={r.name} />
            ))}
          </datalist>
        </Field>
      </div>
      <Field label="Extensions" hint="Comma-separated, such as pg_stat_statements, postgis">
        <input value={extensions} onChange={(e) => setExtensions(e.target.value)} />
      </Field>
      <Field label="Schemas" hint="Comma-separated; owned by the owner">
        <input value={schemas} onChange={(e) => setSchemas(e.target.value)} />
      </Field>
      <Field label="When the resource is deleted">
        <select value={reclaim} onChange={(e) => setReclaim(e.target.value)}>
          <option value="retain">Keep the database (retain)</option>
          <option value="delete">Drop the database (delete)</option>
        </select>
      </Field>
      <details className="more">
        <summary>Advanced</summary>
        <div className="row">
          <Field label="Resource name" hint="Default: CLUSTER-NAME">
            <input value={resourceName} onChange={(e) => setResourceName(e.target.value)} />
          </Field>
          <Field label="Template">
            <input value={template} onChange={(e) => setTemplate(e.target.value)} placeholder="template1" />
          </Field>
          <Field label="Encoding">
            <input value={encoding} onChange={(e) => setEncoding(e.target.value)} placeholder="UTF8" />
          </Field>
        </div>
        <div className="row">
          <Field label="Locale">
            <input value={locale} onChange={(e) => setLocale(e.target.value)} />
          </Field>
          <Field label="Locale provider">
            <select value={localeProvider} onChange={(e) => setLocaleProvider(e.target.value)}>
              <option value="">default</option>
              <option value="libc">libc</option>
              <option value="icu">icu</option>
              <option value="builtin">builtin</option>
            </select>
          </Field>
          <Field label="Tablespace">
            <input value={tablespace} onChange={(e) => setTablespace(e.target.value)} />
          </Field>
          <Field label="Connection limit" hint="-1 means no limit">
            <input type="number" min={-1} value={connLimit} onChange={(e) => setConnLimit(e.target.value)} />
          </Field>
        </div>
      </details>
      <Submit busy={busy} error={error} />
    </form>
  )
}

export function DatabaseDropForm({ base, db, onPlanned }: { base: string; db: Database; onPlanned: (p: Plan) => void }) {
  const [keepData, setKeepData] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault()
        submit(`${base}/databases/plan`, { action: 'drop', drop: { name: db.name, keepData } })
      }}
    >
      <p>
        The operator runs <code>DROP DATABASE {db.name}</code> once the <code>{db.resource}</code> resource is deleted with its
        reclaim policy set to delete.
      </p>
      <label className="check">
        <input type="checkbox" checked={keepData} onChange={(e) => setKeepData(e.target.checked)} /> Keep the data: delete the
        resource only and leave the database in PostgreSQL, unmanaged
      </label>
      <Submit busy={busy} error={error} danger={!keepData} />
    </form>
  )
}

type PasswordMode = 'default' | 'secret' | 'none'

export function RoleCreateForm({ base, onPlanned }: { base: string; onPlanned: (p: Plan) => void }) {
  const [name, setName] = useState('')
  const [attrs, setAttrs] = useState<Record<string, boolean>>({ login: true })
  const [inRoles, setInRoles] = useState('')
  const [connLimit, setConnLimit] = useState('')
  const [validUntil, setValidUntil] = useState('')
  const [comment, setComment] = useState('')
  const [password, setPassword] = useState<PasswordMode>('default')
  const [secret, setSecret] = useState('')
  const [inClusterSpec, setInClusterSpec] = useState(false)
  const [reclaim, setReclaim] = useState('retain')
  const [resourceName, setResourceName] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)

  const flag = (k: string, label: string) => (
    <label className="check" key={k}>
      <input type="checkbox" checked={!!attrs[k]} onChange={(e) => setAttrs((a) => ({ ...a, [k]: e.target.checked }))} /> {label}
    </label>
  )

  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const create: Record<string, unknown> = { name: name.trim() }
    for (const [k, v] of Object.entries(attrs)) if (v) create[k] = true
    if (splitList(inRoles).length) create.inRoles = splitList(inRoles)
    if (connLimit.trim()) create.connectionLimit = Number(connLimit)
    if (validUntil) create.validUntil = localToRFC3339(validUntil)
    if (comment.trim()) create.comment = comment.trim()
    if (password === 'secret') create.passwordSecret = secret.trim()
    if (password === 'none') create.noPassword = true
    if (inClusterSpec) {
      create.inClusterSpec = true
    } else {
      create.reclaimPolicy = reclaim
      if (resourceName.trim()) create.resourceName = resourceName.trim()
    }
    submit(`${base}/roles/plan`, { action: 'create', create })
  }

  return (
    <form className="form" onSubmit={onSubmit}>
      <Field label="Role name">
        <input required value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <fieldset>
        <legend>Attributes</legend>
        <div className="radio-row">
          {flag('login', 'LOGIN')}
          {flag('createdb', 'CREATEDB')}
          {flag('createrole', 'CREATEROLE')}
          {flag('replication', 'REPLICATION')}
          {flag('bypassrls', 'BYPASSRLS')}
          {flag('noinherit', 'NOINHERIT')}
          {flag('superuser', 'SUPERUSER')}
        </div>
      </fieldset>
      <Field label="Member of" hint="Comma-separated role names">
        <input value={inRoles} onChange={(e) => setInRoles(e.target.value)} />
      </Field>
      <fieldset>
        <legend>Password</legend>
        <Radio name="pw" value="default" current={password} onChange={setPassword}>
          {inClusterSpec ? 'Not managed by the operator' : 'Generated by the operator for login roles (CNPG 1.31+)'}
        </Radio>
        <Radio name="pw" value="secret" current={password} onChange={setPassword}>
          From an existing basic-auth Secret
        </Radio>
        {password === 'secret' && (
          <div className="indent">
            <input required value={secret} onChange={(e) => setSecret(e.target.value)} placeholder="Secret name" aria-label="Secret name" />
          </div>
        )}
        <Radio name="pw" value="none" current={password} onChange={setPassword}>
          No password (password login disabled)
        </Radio>
      </fieldset>
      <fieldset>
        <legend>Managed as</legend>
        <Radio name="via" value="resource" current={inClusterSpec ? 'spec' : 'resource'} onChange={() => setInClusterSpec(false)}>
          A <code>DatabaseRole</code> resource (CNPG 1.30+)
        </Radio>
        <Radio name="via" value="spec" current={inClusterSpec ? 'spec' : 'resource'} onChange={() => setInClusterSpec(true)}>
          An entry in the cluster's <code>spec.managed.roles</code>
        </Radio>
        {!inClusterSpec && (
          <div className="indent row">
            <Field label="When the resource is deleted">
              <select value={reclaim} onChange={(e) => setReclaim(e.target.value)}>
                <option value="retain">Keep the role (retain)</option>
                <option value="delete">Drop the role (delete)</option>
              </select>
            </Field>
            <Field label="Resource name" hint="Default: CLUSTER-NAME">
              <input value={resourceName} onChange={(e) => setResourceName(e.target.value)} />
            </Field>
          </div>
        )}
      </fieldset>
      <details className="more">
        <summary>Advanced</summary>
        <div className="row">
          <Field label="Connection limit" hint="-1 means no limit">
            <input type="number" min={-1} value={connLimit} onChange={(e) => setConnLimit(e.target.value)} />
          </Field>
          <Field label="Valid until" hint="In your browser's time zone">
            <input type="datetime-local" value={validUntil} onChange={(e) => setValidUntil(e.target.value)} />
          </Field>
        </div>
        <Field label="Comment">
          <input value={comment} onChange={(e) => setComment(e.target.value)} />
        </Field>
      </details>
      <Submit busy={busy} error={error} />
    </form>
  )
}

export function RoleDropForm({ base, role, onPlanned }: { base: string; role: Role; onPlanned: (p: Plan) => void }) {
  const [keep, setKeep] = useState(false)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault()
        submit(`${base}/roles/plan`, { action: 'drop', drop: { name: role.name, keep } })
      }}
    >
      <p>
        The operator drops role <code>{role.name}</code> in PostgreSQL. It is managed in{' '}
        {role.resource ? (
          <>
            the <code>{role.resource}</code> DatabaseRole
          </>
        ) : (
          <>the cluster's spec</>
        )}
        .
      </p>
      <label className="check">
        <input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} /> Keep the role in PostgreSQL; only stop
        managing it
      </label>
      <Submit busy={busy} error={error} danger={!keep} />
    </form>
  )
}
