import { useState, type FormEvent } from "react";
import {
  api,
  errorText,
  type Access,
  type BackupTargets,
  type Database,
  type Plan,
  type StoreInfo,
} from "./api";
import { Radio, Submit, usePlanSubmit } from "./Forms";
import { ago, when } from "./format";
import { useLoad } from "./hooks";
import { ActionButton, Alert, Empty, Field, Spinner } from "./ui";

// Backup targets: Barman Cloud plugin ObjectStores. Like everything else,
// each change only plans; the plan dialog asks before anything is stored.

const PROVIDERS = [
  ["s3", "Amazon S3 or S3-compatible"],
  ["azure", "Azure Blob Storage"],
  ["gcs", "Google Cloud Storage"],
] as const;
type Provider = (typeof PROVIDERS)[number][0];

const AUTH: Record<Provider, [string, string, string[]][]> = {
  s3: [
    [
      "keys",
      "Access keys in a Secret",
      [
        "ACCESS_KEY_ID",
        "ACCESS_SECRET_KEY",
        "ACCESS_SESSION_TOKEN",
        "ACCESS_REGION",
      ],
    ],
    ["iam", "IAM role of the pods (EKS IRSA or Pod Identity)", []],
  ],
  azure: [
    [
      "storage-key",
      "Storage account key in a Secret",
      ["AZURE_STORAGE_ACCOUNT", "AZURE_STORAGE_KEY"],
    ],
    [
      "sas-token",
      "SAS token in a Secret",
      ["AZURE_STORAGE_ACCOUNT", "AZURE_STORAGE_SAS_TOKEN"],
    ],
    [
      "connection-string",
      "Connection string in a Secret",
      ["AZURE_CONNECTION_STRING"],
    ],
    ["azure-ad", "AKS workload identity", []],
    ["azure-default", "DefaultAzureCredential", []],
  ],
  gcs: [
    ["keys", "Service account key (JSON) in a Secret", ["gcsCredentials"]],
    ["gke", "GKE Workload Identity", []],
  ],
};
const OPTIONAL_KEYS = new Set(["ACCESS_SESSION_TOKEN", "ACCESS_REGION"]);

const PATH_HINT: Record<Provider, string> = {
  s3: "s3://bucket/path",
  azure: "https://ACCOUNT.blob.core.windows.net/CONTAINER/path",
  gcs: "gs://bucket/path",
};

const COMPRESSIONS = ["", "gzip", "bzip2", "lz4", "snappy", "xz", "zstd"];

function lastBackup(s: StoreInfo): string | undefined {
  let newest: string | undefined;
  for (const sv of s.servers)
    if (sv.lastSuccessful && (!newest || sv.lastSuccessful > newest))
      newest = sv.lastSuccessful;
  return newest;
}

export function BackupTargetCard({
  base,
  cluster,
  current,
  access,
  bump,
  onCreate,
  onEdit,
  onAttach,
  onPlanned,
}: {
  base: string;
  cluster: string;
  current?: string;
  access?: Access;
  bump: number;
  onCreate: () => void;
  onEdit: (s: StoreInfo) => void;
  onAttach: (stores: string[], store?: string) => void;
  onPlanned: (p: Plan) => void;
}) {
  const t = useLoad(
    () => api<BackupTargets>(`${base}/targets`),
    `${base}#${bump}`,
  );
  const [error, setError] = useState<string>();
  const plan = async (path: string, body: unknown) => {
    setError(undefined);
    try {
      onPlanned(await api<Plan>(path, { method: "POST", body }));
    } catch (e) {
      setError(errorText(e));
    }
  };
  const inCore = t.data?.inCore.find((c) => c.name === cluster);
  const mine = t.data?.stores.find((s) => s.name === current);
  const names = (t.data?.stores ?? []).map((s) => s.name);
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Backup target</h2>
          <p className="muted">
            Where WAL and base backups go: a Barman Cloud plugin{" "}
            <code>ObjectStore</code> in this namespace.
          </p>
        </div>
        <ActionButton access={access?.createObjectStore} onClick={onCreate}>
          New target…
        </ActionButton>
      </div>
      {error && <Alert>{error}</Alert>}
      {t.error && <Alert>{t.error}</Alert>}
      {t.data?.pluginMissing && (
        <Alert kind="warn">
          The Barman Cloud plugin is not installed in this Kubernetes cluster
          (no <code>ObjectStore</code> resource type). Install
          plugin-barman-cloud, which needs cert-manager, to use backup targets.
        </Alert>
      )}
      {inCore && (
        <Alert kind="warn">
          <strong>{cluster}</strong> uses in-core Barman Cloud (
          <code>spec.backup.barmanObjectStore</code> to {inCore.destinationPath}
          ), which CNPG 1.32 removes.{" "}
          <ActionButton
            small
            access={access?.lifecycle}
            onClick={() => plan(`${base}/target/migrate/plan`, {})}
          >
            Move to the plugin…
          </ActionButton>
          <div className="sub">
            Creates an ObjectStore with the same bucket, credentials and
            retention, then switches the cluster and its schedules.
          </div>
        </Alert>
      )}
      {!inCore && (
        <dl className="kv">
          <dt>This cluster</dt>
          <dd>
            {current ? (
              <>
                archives to <code>{current}</code>
                {mine && (
                  <span className="muted"> · {mine.destinationPath}</span>
                )}{" "}
                <ActionButton
                  small
                  access={access?.lifecycle}
                  onClick={() => onAttach(names, current)}
                >
                  Change…
                </ActionButton>{" "}
                <ActionButton
                  small
                  danger
                  access={access?.lifecycle}
                  onClick={() => plan(`${base}/target/detach/plan`, {})}
                >
                  Stop archiving…
                </ActionButton>
              </>
            ) : (
              <>
                <span className="warn-text">
                  no object store: no WAL archive, so no point-in-time recovery
                </span>{" "}
                {!!t.data?.stores.length && (
                  <ActionButton
                    small
                    access={access?.lifecycle}
                    onClick={() => onAttach(names)}
                  >
                    Attach a target…
                  </ActionButton>
                )}
              </>
            )}
          </dd>
        </dl>
      )}
      {!t.data ? (
        !t.error && (
          <Empty>
            <Spinner /> Reading object stores…
          </Empty>
        )
      ) : t.data.stores.length === 0 ? (
        !t.data.pluginMissing && (
          <Empty>
            No ObjectStore in this namespace yet. Create one, then attach it to
            the cluster.
          </Empty>
        )
      ) : (
        <table className="table compact">
          <thead>
            <tr>
              <th>ObjectStore</th>
              <th>Destination</th>
              <th>Sign-in</th>
              <th>Retention</th>
              <th>Clusters</th>
              <th>Last backup</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {t.data.stores.map((s) => {
              const last = lastBackup(s);
              return (
                <tr key={s.name}>
                  <td className="mono">
                    {s.name}
                    {s.name === current && (
                      <span className="pill pill-ok"> this cluster</span>
                    )}
                  </td>
                  <td className="mono">
                    {s.destinationPath}
                    {s.endpointURL && (
                      <div className="sub">{s.endpointURL}</div>
                    )}
                  </td>
                  <td>
                    {s.provider} · {s.auth}
                    {s.secret && <div className="sub">Secret {s.secret}</div>}
                  </td>
                  <td>
                    {s.retention || <span className="muted">keep all</span>}
                  </td>
                  <td>
                    {s.clusters.length ? (
                      s.clusters.join(", ")
                    ) : (
                      <span className="muted">none</span>
                    )}
                  </td>
                  <td title={when(last)}>{last ? `${ago(last)} ago` : "–"}</td>
                  <td className="right row-actions">
                    {s.name !== current && !inCore && (
                      <ActionButton
                        small
                        access={access?.lifecycle}
                        onClick={() => onAttach(names, s.name)}
                      >
                        Use…
                      </ActionButton>
                    )}
                    <ActionButton
                      small
                      access={access?.editObjectStore}
                      onClick={() => onEdit(s)}
                    >
                      Edit…
                    </ActionButton>
                    <ActionButton
                      small
                      danger
                      access={access?.deleteObjectStore}
                      onClick={() =>
                        plan(
                          `${base}/targets/${encodeURIComponent(s.name)}/plan`,
                          { action: "delete" },
                        )
                      }
                    >
                      Delete…
                    </ActionButton>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </section>
  );
}

// StoreForm creates an ObjectStore, or edits one when `edit` is given.
// Credential values go to the server once, in the plan request, and are
// never shown back.
export function StoreForm({
  base,
  edit,
  onPlanned,
}: {
  base: string;
  edit?: StoreInfo;
  onPlanned: (p: Plan) => void;
}) {
  const [name, setName] = useState("");
  const [provider, setProvider] = useState<Provider>(
    (edit?.provider || "s3") as Provider,
  );
  const [path, setPath] = useState(edit?.destinationPath ?? "");
  const [endpoint, setEndpoint] = useState(edit?.endpointURL ?? "");
  const [ca, setCa] = useState(edit?.endpointCA ?? "");
  const [auth, setAuth] = useState(
    edit?.auth || AUTH[(edit?.provider || "s3") as Provider][0][0],
  );
  const [secret, setSecret] = useState(edit?.secret ?? "");
  const [secretMode, setSecretMode] = useState<"new" | "existing">(
    edit ? "existing" : "new",
  );
  const [creds, setCreds] = useState<Record<string, string>>({});
  const [retention, setRetention] = useState("30d");
  const [walComp, setWalComp] = useState(edit?.walCompression ?? "gzip");
  const [dataComp, setDataComp] = useState(edit?.dataCompression ?? "");
  const [enc, setEnc] = useState(edit?.encryption ?? "");
  const { busy, error, submit } = usePlanSubmit(onPlanned);

  const methods = AUTH[provider];
  const keys = methods.find((m) => m[0] === auth)?.[2] ?? [];
  const pickProvider = (p: Provider) => {
    setProvider(p);
    setAuth(AUTH[p][0][0]);
    setCreds({});
    if (p !== "s3") setEnc("");
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    const typed: Record<string, string> = {};
    for (const k of keys) if (creds[k]?.trim()) typed[k] = creds[k].trim();
    const withCreds =
      keys.length > 0 && secretMode === "new" && Object.keys(typed).length > 0;
    if (edit) {
      const body: Record<string, unknown> = { action: "edit" };
      if (path.trim() !== edit.destinationPath)
        body.destinationPath = path.trim();
      if (endpoint.trim() !== (edit.endpointURL ?? ""))
        body.endpointURL = endpoint.trim();
      if (ca.trim() !== (edit.endpointCA ?? "")) body.endpointCA = ca.trim();
      if (auth !== edit.auth) body.auth = auth;
      if (keys.length && secret.trim() !== (edit.secret ?? ""))
        body.secret = secret.trim();
      if (walComp !== (edit.walCompression ?? ""))
        body.walCompression = walComp;
      if (dataComp !== (edit.dataCompression ?? ""))
        body.dataCompression = dataComp;
      if (enc !== (edit.encryption ?? "")) body.encryption = enc;
      if (withCreds) body.credentials = typed;
      submit(`${base}/targets/${encodeURIComponent(edit.name)}/plan`, body);
      return;
    }
    const body: Record<string, unknown> = {
      name: name.trim(),
      provider,
      destinationPath: path.trim(),
      auth,
    };
    if (endpoint.trim()) body.endpointURL = endpoint.trim();
    if (ca.trim()) body.endpointCA = ca.trim();
    if (keys.length && secret.trim()) body.secret = secret.trim();
    if (withCreds) body.credentials = typed;
    if (retention.trim()) body.retentionPolicy = retention.trim();
    if (walComp) body.walCompression = walComp;
    if (dataComp) body.dataCompression = dataComp;
    if (enc) body.encryption = enc;
    submit(`${base}/targets/plan`, body);
  };

  return (
    <form className="form" onSubmit={onSubmit} autoComplete="off">
      <p className="muted">
        {edit ? (
          <>
            Patches <code>{edit.name}</code>; only what you change is sent.
            Change the retention policy from the CLI with{" "}
            <code>cnpg-admin backup retention</code>.
          </>
        ) : (
          <>
            Creates a Barman Cloud plugin <code>ObjectStore</code>. Nothing is
            archived until a cluster uses it.
          </>
        )}
      </p>
      {!edit && (
        <Field label="Name">
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            required
            pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
            placeholder="s3-main"
          />
        </Field>
      )}
      <div className="radio-row">
        {PROVIDERS.map(([p, label]) => (
          <Radio
            key={p}
            name="provider"
            value={p}
            current={provider}
            onChange={pickProvider}
          >
            {label}
          </Radio>
        ))}
      </div>
      <Field
        label="Destination"
        hint={`Bucket or container and a folder: ${PATH_HINT[provider]}`}
      >
        <input
          className="mono"
          value={path}
          onChange={(e) => setPath(e.target.value)}
          required
          placeholder={PATH_HINT[provider]}
          spellCheck={false}
        />
      </Field>
      {provider !== "gcs" && (
        <div className="row">
          <Field
            label="Endpoint URL"
            hint={
              provider === "s3"
                ? "Only for MinIO, Ceph, R2 and other S3-compatible stores."
                : "Only for Azurite."
            }
          >
            <input
              value={endpoint}
              onChange={(e) => setEndpoint(e.target.value)}
              placeholder="https://minio.minio:9000"
              spellCheck={false}
            />
          </Field>
          <Field
            label="Endpoint CA"
            hint="Secret (or Secret/key) with the CA bundle, for a private certificate. Key ca.crt by default."
          >
            <input
              value={ca}
              onChange={(e) => setCa(e.target.value)}
              placeholder="minio-ca"
              spellCheck={false}
            />
          </Field>
        </div>
      )}
      <Field label="Sign-in">
        <select value={auth} onChange={(e) => setAuth(e.target.value)}>
          {methods.map(([v, label]) => (
            <option key={v} value={v}>
              {label}
            </option>
          ))}
        </select>
      </Field>
      {keys.length === 0 ? (
        <p className="muted small">
          No Secret needed: the pods' identity signs in. The plan says what to
          set up on the cloud side.
        </p>
      ) : (
        <>
          <div className="radio-row">
            <Radio
              name="secretMode"
              value="new"
              current={secretMode}
              onChange={setSecretMode}
            >
              {edit ? "Enter new keys (replaces them)" : "Enter the keys"}
            </Radio>
            <Radio
              name="secretMode"
              value="existing"
              current={secretMode}
              onChange={setSecretMode}
            >
              {edit ? "Keep the keys" : "Use an existing Secret"}
            </Radio>
          </div>
          <Field
            label="Secret"
            hint={
              secretMode === "new"
                ? `Written by this change${edit ? "" : `; default ${name.trim() || "NAME"}-creds`}. Values are never shown again.`
                : `Must hold ${keys.filter((k) => !OPTIONAL_KEYS.has(k)).join(", ")}.`
            }
          >
            <input
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
              required={secretMode === "existing" && !edit}
              placeholder={
                edit ? edit.secret : `${name.trim() || "NAME"}-creds`
              }
              spellCheck={false}
            />
          </Field>
          {secretMode === "new" && (
            <div className="row">
              {keys.map((k) => (
                <Field
                  key={k}
                  label={k}
                  hint={OPTIONAL_KEYS.has(k) ? "optional" : undefined}
                >
                  {k === "gcsCredentials" ? (
                    <textarea
                      className="mono"
                      rows={4}
                      value={creds[k] ?? ""}
                      onChange={(e) =>
                        setCreds({ ...creds, [k]: e.target.value })
                      }
                      placeholder='{"type": "service_account", ...}'
                      spellCheck={false}
                      required={!edit}
                    />
                  ) : (
                    <input
                      type={
                        k === "ACCESS_KEY_ID" ||
                        k === "AZURE_STORAGE_ACCOUNT" ||
                        k === "ACCESS_REGION"
                          ? "text"
                          : "password"
                      }
                      value={creds[k] ?? ""}
                      onChange={(e) =>
                        setCreds({ ...creds, [k]: e.target.value })
                      }
                      required={!edit && !OPTIONAL_KEYS.has(k)}
                      autoComplete="off"
                      spellCheck={false}
                    />
                  )}
                </Field>
              ))}
            </div>
          )}
        </>
      )}
      <div className="row">
        {!edit && (
          <Field
            label="Retention"
            hint="Base backups and WAL older than this are deleted: 30d, 4w, 3m. Empty keeps everything."
          >
            <input
              value={retention}
              onChange={(e) => setRetention(e.target.value)}
              pattern="([1-9][0-9]*[dwm])?"
            />
          </Field>
        )}
        <Field label="WAL compression">
          <select value={walComp} onChange={(e) => setWalComp(e.target.value)}>
            {COMPRESSIONS.map((c) => (
              <option key={c} value={c}>
                {c || "none"}
              </option>
            ))}
          </select>
        </Field>
        <Field label="Base backup compression">
          <select
            value={dataComp}
            onChange={(e) => setDataComp(e.target.value)}
          >
            {COMPRESSIONS.map((c) => (
              <option key={c} value={c}>
                {c || "none"}
              </option>
            ))}
          </select>
        </Field>
        {provider === "s3" && (
          <Field label="Server-side encryption">
            <select value={enc} onChange={(e) => setEnc(e.target.value)}>
              <option value="">none</option>
              <option value="AES256">AES256</option>
              <option value="aws:kms">aws:kms</option>
            </select>
          </Field>
        )}
      </div>
      <Submit busy={busy} error={error} />
    </form>
  );
}

export function AttachForm({
  base,
  cluster,
  stores,
  initial,
  onPlanned,
}: {
  base: string;
  cluster: string;
  stores: string[];
  initial?: string;
  onPlanned: (p: Plan) => void;
}) {
  const [store, setStore] = useState(initial ?? stores[0] ?? "");
  const [server, setServer] = useState("");
  const { busy, error, submit } = usePlanSubmit(onPlanned);
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        const body: Record<string, unknown> = { store };
        if (server.trim()) body.serverName = server.trim();
        submit(`${base}/target/attach/plan`, body);
      }}
    >
      <p className="muted">
        Sets the Barman Cloud plugin as <strong>{cluster}</strong>'s WAL
        archiver. The operator adds the plugin's sidecar, so pods are recreated
        one by one.
      </p>
      <Field label="ObjectStore">
        <select value={store} onChange={(e) => setStore(e.target.value)}>
          {stores.map((s) => (
            <option key={s} value={s}>
              {s}
            </option>
          ))}
        </select>
      </Field>
      <Field
        label="Server name"
        hint={`The folder in the store. Default: ${cluster}. Two clusters must never share one.`}
      >
        <input
          value={server}
          onChange={(e) => setServer(e.target.value)}
          placeholder={cluster}
          pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
        />
      </Field>
      <Submit busy={busy} error={error} />
    </form>
  );
}

export function ReloadForm({
  base,
  cluster,
  onPlanned,
}: {
  base: string;
  cluster: string;
  onPlanned: (p: Plan) => void;
}) {
  const { busy, error, submit } = usePlanSubmit(onPlanned);
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        submit(`${base}/reload/plan`, {});
      }}
    >
      <p className="muted">
        Has the operator reconcile <strong>{cluster}</strong> again, as{" "}
        <code>kubectl cnpg reload</code> does. Each instance rereads its
        configuration, Secrets and ConfigMaps, so a rotated certificate or
        changed setting takes effect. Nothing restarts.
      </p>
      <Submit busy={busy} error={error} />
    </form>
  );
}

const DB_PRIVS = ["connect", "create", "temporary", "all"];
const SCHEMA_PRIVS = ["usage", "create"];

export function PermissionsForm({
  base,
  db,
  onPlanned,
}: {
  base: string;
  db: Database;
  onPlanned: (p: Plan) => void;
}) {
  const [schema, setSchema] = useState("");
  const [privs, setPrivs] = useState<string[]>(["connect"]);
  const [roles, setRoles] = useState("");
  const [kind, setKind] = useState<"grant" | "revoke">("grant");
  const { busy, error, submit } = usePlanSubmit(onPlanned);
  const options = schema ? SCHEMA_PRIVS : DB_PRIVS;
  const toggle = (p: string) =>
    setPrivs(privs.includes(p) ? privs.filter((x) => x !== p) : [...privs, p]);
  const grants = db.grants ?? [];
  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        submit(`${base}/databases/plan`, {
          action: "permissions",
          permissions: {
            database: db.name,
            schema: schema || undefined,
            privileges: privs.filter((p) => options.includes(p)),
            roles: roles
              .split(",")
              .map((r) => r.trim())
              .filter(Boolean),
            revoke: kind === "revoke",
          },
        });
      }}
    >
      <p className="muted">
        Declared in the <code>{db.resource}</code> Database resource (CNPG 1.31
        or later); the operator runs the GRANT or REVOKE.
      </p>
      {grants.length > 0 ? (
        <table className="table compact">
          <thead>
            <tr>
              <th>On</th>
              <th>Privilege</th>
              <th>Role</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {grants.map((g, i) => (
              <tr key={i}>
                <td>{g.schema ? `schema ${g.schema}` : "database"}</td>
                <td>{g.privilege.toUpperCase()}</td>
                <td className="mono">{g.role}</td>
                <td>
                  <span
                    className={`pill ${g.type === "grant" ? "pill-ok" : "pill-bad"}`}
                  >
                    {g.type}
                  </span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
        <p className="muted small">
          None declared: PostgreSQL defaults apply (CONNECT and TEMPORARY to
          PUBLIC, everything to the owner).
        </p>
      )}
      <div className="radio-row">
        <Radio name="kind" value="grant" current={kind} onChange={setKind}>
          Grant
        </Radio>
        <Radio name="kind" value="revoke" current={kind} onChange={setKind}>
          Revoke
        </Radio>
      </div>
      <Field label="On">
        <select
          value={schema}
          onChange={(e) => {
            setSchema(e.target.value);
            setPrivs([e.target.value ? "usage" : "connect"]);
          }}
        >
          <option value="">The database itself</option>
          {(db.schemas ?? []).map((s) => (
            <option key={s} value={s}>
              Schema {s}
            </option>
          ))}
        </select>
      </Field>
      <Field label="Privileges">
        <div className="radio-row">
          {options.map((p) => (
            <label key={p} className="check">
              <input
                type="checkbox"
                checked={privs.includes(p)}
                onChange={() => toggle(p)}
              />{" "}
              {p.toUpperCase()}
            </label>
          ))}
        </div>
      </Field>
      <Field label="Roles" hint="Comma-separated. public means every role.">
        <input
          value={roles}
          onChange={(e) => setRoles(e.target.value)}
          required
          placeholder="app, reporting"
          spellCheck={false}
        />
      </Field>
      {kind === "revoke" && (
        <Alert kind="warn">
          A revoke only removes what was granted to the role itself. To lock a
          database down, also revoke CONNECT from public.
        </Alert>
      )}
      <Submit busy={busy} error={error} danger={kind === "revoke"} />
    </form>
  );
}
