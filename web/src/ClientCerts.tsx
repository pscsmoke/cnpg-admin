import { useState, type FormEvent } from 'react'
import { api, errorText, type Access, type Plan, type Role } from './api'
import { Radio, Submit, usePlanSubmit } from './Forms'
import { when } from './format'
import { useLoad } from './hooks'
import { ActionButton, Alert, Empty, Field, Modal, Spinner } from './ui'

// TLS client certificates: list them, have the operator issue one for a
// DatabaseRole, sign one with the client CA, renew, revoke, and download
// the files. Changes only plan; the plan dialog asks before anything is
// written. The download is a POST and is audited, as a password reveal is.

const REFRESH_MS = 30000

export interface CertHBA {
  accepts: boolean
  passwordToo?: boolean
  rule?: string
  conditional?: boolean
  text: string
}

export interface ClientCert {
  secret: string
  pending?: boolean
  user: string
  source: 'operator' | 'cnpg-admin' | 'kubectl-cnpg' | 'cert-manager' | 'other'
  databaseRole?: string
  serial?: string
  notBefore?: string
  expires?: string
  autoRenew: boolean
  renewBefore?: string
  renewable: boolean
  message?: string
  hba: CertHBA
  level: 'ok' | 'warning' | 'critical' | 'unknown'
  text: string
}

export interface ClientCertInventory {
  namespace: string
  cluster: string
  clientCA: string
  clientCAExpires?: string
  canSign: boolean
  cannotSign?: string
  certs: ClientCert[]
}

interface Bundle extends ClientCert {
  tlsCrt: string
  tlsKey: string
  caCrt: string
  host: string
  port: string
  dbname: string
  conninfo: string
}

const sourceText: Record<ClientCert['source'], string> = {
  operator: 'operator',
  'cnpg-admin': 'cnpg-admin',
  'kubectl-cnpg': 'kubectl cnpg',
  'cert-manager': 'cert-manager',
  other: 'other tool',
}

const glyph: Record<string, string> = { ok: '✓', warning: '!', critical: '✖', unknown: '?' }

function day(iso?: string): string {
  return iso ? new Date(iso).toLocaleDateString() : '–'
}

function loginText(h: CertHBA): string {
  if (!h.accepts) return 'no cert rule'
  if (h.passwordToo) return 'cert + password'
  if (h.conditional) return 'cert, some dbs/addresses'
  return 'cert'
}

type Dialog = { kind: 'new' } | { kind: 'renew'; cert: ClientCert } | { kind: 'revoke'; cert: ClientCert } | { kind: 'download'; cert: ClientCert }

export function ClientCertsCard({ base, cluster, access, bump, onPlanned }: { base: string; cluster: string; access?: Access; bump: number; onPlanned: (p: Plan) => void }) {
  const inv = useLoad(() => api<ClientCertInventory>(`${base}/client-certs`), `${base}#${bump}`, REFRESH_MS)
  const [dialog, setDialog] = useState<Dialog>()
  const planned = (p: Plan) => {
    setDialog(undefined)
    onPlanned(p)
  }
  const v = inv.data
  return (
    <section className="card">
      <div className="card-head">
        <p className="muted">
          Client certificates let a user log in without a password. PostgreSQL takes one only when pg_hba has a <code>cert</code> rule
          for the user, so the Login column checks that too. PostgreSQL in CNPG does not check revocation: a revoked certificate's
          copies work until they expire unless the user's cert rule goes as well.
        </p>
        <ActionButton access={access?.issueClientCert ?? access?.autoClientCert} onClick={() => setDialog({ kind: 'new' })}>
          New certificate…
        </ActionButton>
      </div>
      {access?.listClientCerts && !access.listClientCerts.allowed && (
        <Alert kind="warn">Listing needs “list” on Secrets in {inv.data?.namespace ?? 'the namespace'}: {access.listClientCerts.reason}</Alert>
      )}
      {inv.error && <Alert>{inv.error}</Alert>}
      {!v ? (
        !inv.error && (
          <Empty>
            <Spinner /> Reading certificates…
          </Empty>
        )
      ) : v.certs.length === 0 ? (
        <Empty>No client certificates. Users log in with passwords.</Empty>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>User</th>
              <th>Made by</th>
              <th>Expires</th>
              <th>Renewal</th>
              <th>Login</th>
              <th>Status</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {v.certs.map((c) => (
              <tr key={c.secret}>
                <td>
                  <strong className="mono">{c.user}</strong>
                  <div className="sub mono">{c.secret}</div>
                </td>
                <td>{sourceText[c.source]}</td>
                <td title={when(c.expires)}>{c.pending ? <span className="muted">pending</span> : day(c.expires)}</td>
                <td>{c.autoRenew ? `auto${c.renewBefore ? `, ${c.renewBefore} ahead` : ''}` : 'manual'}</td>
                <td title={c.hba.text}>{loginText(c.hba)}</td>
                <td>
                  <span className={`badge support-${c.level}`} title={c.text}>
                    {glyph[c.level]} {c.level}
                  </span>
                </td>
                <td className="right row-actions">
                  {!c.pending && (
                    <ActionButton small access={access?.listClientCerts} onClick={() => setDialog({ kind: 'download', cert: c })}>
                      Files…
                    </ActionButton>
                  )}
                  {c.renewable && (
                    <ActionButton small access={access?.renewClientCert} onClick={() => setDialog({ kind: 'renew', cert: c })}>
                      Renew…
                    </ActionButton>
                  )}
                  {!c.pending && c.source !== 'cert-manager' && (
                    <ActionButton small danger access={access?.revokeClientCert} onClick={() => setDialog({ kind: 'revoke', cert: c })}>
                      Revoke…
                    </ActionButton>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {v && v.certs.some((c) => c.level !== 'ok') && (
        <ul className="findings">
          {v.certs
            .filter((c) => c.level !== 'ok')
            .map((c) => (
              <li key={c.secret}>
                <span className={`badge support-${c.level}`}>{glyph[c.level]}</span>
                <span>
                  <code>{c.secret}</code>: {c.text}
                </span>
              </li>
            ))}
        </ul>
      )}
      {v && (
        <p className="muted">
          Signed by the client CA in Secret <code>{v.clientCA}</code>
          {v.clientCAExpires ? `, which expires ${day(v.clientCAExpires)}` : ''}.{!v.canSign && ` ${v.cannotSign}`}
        </p>
      )}

      {dialog?.kind === 'new' && v && (
        <Modal title={`New client certificate for ${cluster}`} onClose={() => setDialog(undefined)} wide>
          <NewCertForm base={base} inv={v} access={access} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'renew' && (
        <Modal title={`Renew ${dialog.cert.user}'s certificate`} onClose={() => setDialog(undefined)}>
          <RenewForm base={base} cert={dialog.cert} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'revoke' && (
        <Modal title={`Revoke ${dialog.cert.user}'s certificate`} onClose={() => setDialog(undefined)}>
          <RevokeForm base={base} cert={dialog.cert} onPlanned={planned} />
        </Modal>
      )}
      {dialog?.kind === 'download' && (
        <Modal title={`Download ${dialog.cert.user}'s certificate`} onClose={() => setDialog(undefined)} wide>
          <DownloadView base={base} cert={dialog.cert} />
        </Modal>
      )}
    </section>
  )
}

function NewCertForm({ base, inv, access, onPlanned }: { base: string; inv: ClientCertInventory; access?: Access; onPlanned: (p: Plan) => void }) {
  const roles = useLoad(() => api<Role[]>(`${base}/roles`), base)
  const loginRoles = (roles.data ?? []).filter((r) => r.attributes.includes('login') && r.ensure !== 'absent')
  const [mode, setMode] = useState<'auto' | 'issue'>(inv.canSign && !loginRoles.some((r) => r.via === 'DatabaseRole') ? 'issue' : 'auto')
  const [user, setUser] = useState('')
  const [days, setDays] = useState('')
  const [renewDays, setRenewDays] = useState('')
  const [secret, setSecret] = useState('')
  const [addHBA, setAddHBA] = useState(true)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const picked = loginRoles.find((r) => r.name === user)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = { action: mode, user: user.trim(), addHBA }
    if (days) body.days = Number(days)
    if (mode === 'auto' && renewDays) body.renewDays = Number(renewDays)
    if (mode === 'issue' && secret.trim()) body.secret = secret.trim()
    submit(`${base}/client-certs/plan`, body)
  }
  const denied = mode === 'issue' ? access?.issueClientCert : access?.autoClientCert
  return (
    <form className="form" onSubmit={onSubmit}>
      <fieldset>
        <legend>Who issues it</legend>
        <Radio name="mode" value="auto" current={mode} onChange={setMode}>
          The operator, and it renews it (a DatabaseRole's clientCertificate, CNPG 1.30+). Recommended.
        </Radio>
        <Radio name="mode" value="issue" current={mode} onChange={setMode}>
          cnpg-admin signs it now with the client CA, like <code>kubectl cnpg certificate</code>. Nothing renews it.
        </Radio>
      </fieldset>
      {mode === 'issue' && !inv.canSign && <Alert kind="warn">{inv.cannotSign}</Alert>}
      {denied && !denied.allowed && <Alert kind="warn">Kubernetes RBAC does not allow this: {denied.reason}</Alert>}
      <div className="row">
        <Field label="PostgreSQL user" hint={mode === 'auto' ? 'A role declared by a DatabaseRole that can log in.' : 'The certificate’s common name; the role must exist and be able to log in.'}>
          <input required list="cert-roles" value={user} onChange={(e) => setUser(e.target.value)} placeholder="app_user" className="mono" />
          <datalist id="cert-roles">
            {loginRoles
              .filter((r) => mode === 'issue' || r.via === 'DatabaseRole')
              .map((r) => (
                <option key={r.name} value={r.name} />
              ))}
          </datalist>
        </Field>
        <Field label="Valid for (days)" hint={mode === 'auto' ? 'Default: the operator’s, 90 days. Setting it needs CNPG 1.31+.' : 'Default 90; never past the CA’s expiry.'}>
          <input type="number" min={1} max={3650} value={days} onChange={(e) => setDays(e.target.value)} placeholder="90" />
        </Field>
        {mode === 'auto' ? (
          <Field label="Renew this many days ahead" hint="Default 7; at most half the lifetime, and only with a lifetime.">
            <input type="number" min={1} value={renewDays} onChange={(e) => setRenewDays(e.target.value)} placeholder="7" disabled={!days} />
          </Field>
        ) : (
          <Field label="Secret" hint="Default CLUSTER-USER-client-tls.">
            <input value={secret} onChange={(e) => setSecret(e.target.value)} className="mono" />
          </Field>
        )}
      </div>
      {mode === 'auto' && picked && picked.via !== 'DatabaseRole' && (
        <Alert kind="warn">{picked.name} is in the cluster spec’s managed roles; only a DatabaseRole can have the operator issue its certificate. Use cnpg-admin instead.</Alert>
      )}
      <label className="check">
        <input type="checkbox" checked={addHBA} onChange={(e) => setAddHBA(e.target.checked)} /> Add a pg_hba <code>cert</code> rule for the user
        if none takes the certificate yet (a reload, no restart)
      </label>
      <Submit busy={busy} error={error} />
    </form>
  )
}

function RenewForm({ base, cert, onPlanned }: { base: string; cert: ClientCert; onPlanned: (p: Plan) => void }) {
  const [days, setDays] = useState('')
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const body: Record<string, unknown> = { action: 'renew' }
    if (days) body.days = Number(days)
    submit(`${base}/client-certs/${encodeURIComponent(cert.secret)}/plan`, body)
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        A new key and certificate for <strong>{cert.user}</strong> replace the ones in <code>{cert.secret}</code>. The old certificate
        (expires {when(cert.expires)}) keeps working until then; pods that mount the Secret get the new files on their own.
      </p>
      <Field label="Valid for (days)" hint="Default 90.">
        <input type="number" min={1} max={3650} value={days} onChange={(e) => setDays(e.target.value)} placeholder="90" />
      </Field>
      <Submit busy={busy} error={error} />
    </form>
  )
}

function RevokeForm({ base, cert, onPlanned }: { base: string; cert: ClientCert; onPlanned: (p: Plan) => void }) {
  const [removeHBA, setRemoveHBA] = useState(true)
  const { busy, error, submit } = usePlanSubmit(onPlanned)
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    submit(`${base}/client-certs/${encodeURIComponent(cert.secret)}/plan`, { action: 'revoke', removeHBA })
  }
  return (
    <form className="form" onSubmit={onSubmit}>
      <p className="muted">
        Deletes Secret <code>{cert.secret}</code>
        {cert.source === 'operator' ? ` and turns off the operator’s certificate for DatabaseRole ${cert.databaseRole}` : ''}. PostgreSQL
        does not check revocation, so a copy made earlier still logs in until {when(cert.expires)} unless the user’s cert rule goes too.
      </p>
      <label className="check">
        <input type="checkbox" checked={removeHBA} onChange={(e) => setRemoveHBA(e.target.checked)} /> Also remove pg_hba cert rules
        written for exactly {cert.user} (stops every certificate for the user)
      </label>
      <Submit busy={busy} error={error} danger />
    </form>
  )
}

function saveFile(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'application/x-pem-file' }))
  const a = document.createElement('a')
  a.href = url
  a.download = name
  a.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function DownloadView({ base, cert }: { base: string; cert: ClientCert }) {
  const [b, setB] = useState<Bundle>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const [copied, setCopied] = useState(false)
  const read = async () => {
    setBusy(true)
    setError(undefined)
    try {
      setB(await api<Bundle>(`${base}/client-certs/${encodeURIComponent(cert.secret)}/bundle`, { method: 'POST', body: {} }))
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }
  const copy = async () => {
    if (!b) return
    try {
      await navigator.clipboard.writeText(`psql "${b.conninfo}"`)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1500)
    } catch {
      setCopied(false)
    }
  }
  return (
    <div className="form">
      <dl className="kv">
        <dt>User</dt>
        <dd className="mono">{cert.user}</dd>
        <dt>Secret</dt>
        <dd className="mono">{cert.secret}</dd>
        <dt>Expires</dt>
        <dd>{when(cert.expires)}</dd>
        {cert.serial && (
          <>
            <dt>Serial</dt>
            <dd className="mono">{cert.serial}</dd>
          </>
        )}
        <dt>Login</dt>
        <dd>{cert.hba.text}</dd>
      </dl>
      {error && <Alert>{error}</Alert>}
      {!b ? (
        <div className="actions">
          <span className="muted">Reading the private key is written to the server’s audit log.</span>
          <button type="button" className="btn btn-primary" onClick={read} disabled={busy}>
            {busy ? 'Reading…' : 'Read key and certificate'}
          </button>
        </div>
      ) : (
        <>
          <div className="actions">
            <span className="muted">Save the three files in one folder; keep tls.key private (chmod 600).</span>
            <button type="button" className="btn btn-secondary" onClick={() => saveFile('tls.crt', b.tlsCrt)}>
              tls.crt
            </button>
            <button type="button" className="btn btn-secondary" onClick={() => saveFile('tls.key', b.tlsKey)}>
              tls.key
            </button>
            <button type="button" className="btn btn-secondary" onClick={() => saveFile('ca.crt', b.caCrt)}>
              ca.crt
            </button>
          </div>
          <Field label="Connect from inside the Kubernetes cluster" hint="Through kubectl port-forward, use host=localhost and sslmode=verify-ca.">
            <div className="cred-row mono">
              <span>psql "{b.conninfo}"</span>
              <button type="button" className="btn btn-secondary btn-small" onClick={copy}>
                {copied ? 'Copied' : 'Copy'}
              </button>
            </div>
          </Field>
        </>
      )}
    </div>
  )
}
