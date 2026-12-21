import { useEffect, useMemo, useState, type FormEvent } from "react";
import {
  api,
  type Access,
  type ClusterConfig,
  type Effect,
  type FieldChange,
  type ParameterInfo,
  type Plan,
} from "./api";
import { Submit, usePlanSubmit } from "./Forms";
import { useLoad } from "./hooks";
import { Alert, Empty, Field, Spinner } from "./ui";

// The Config tab edits spec.postgresql.parameters, CPU and memory, and
// volume sizes. Edits are collected here; "Check plan" sends them to the
// server, which builds the diff, marks what needs a restart and has the API
// server dry-run it. Nothing changes until the plan is confirmed.

interface NewParam {
  name: string;
  value: string;
}

type ResKey =
  | "requests.cpu"
  | "requests.memory"
  | "limits.cpu"
  | "limits.memory";
const RES_KEYS: [ResKey, string, string][] = [
  ["requests.cpu", "CPU request", "such as 500m or 2"],
  ["requests.memory", "Memory request", "such as 4Gi"],
  ["limits.cpu", "CPU limit", "empty: no limit"],
  ["limits.memory", "Memory limit", "empty: no limit"],
];

function resOf(c: ClusterConfig, k: ResKey): string {
  const [g, n] = k.split(".") as ["requests" | "limits", "cpu" | "memory"];
  return c[g][n] ?? "";
}

export function EffectBadge({ effect }: { effect?: Effect }) {
  if (!effect) return null;
  const tone =
    effect === "restart" || effect === "rolling update"
      ? "bad"
      : effect === "volume resize" || effect === "in-place resize"
        ? "neutral"
        : "ok";
  return (
    <span className={`pill pill-${tone}`}>
      {effect === "reload" ? "reload" : effect}
    </span>
  );
}

// DiffTable shows a plan's diff: each field before and after, and what it
// takes to apply.
export function DiffTable({ diff }: { diff: FieldChange[] }) {
  return (
    <table className="table compact diff">
      <thead>
        <tr>
          <th>Field</th>
          <th>Now</th>
          <th>After</th>
          <th>Takes effect by</th>
        </tr>
      </thead>
      <tbody>
        {diff.map((d) => (
          <tr key={d.field}>
            <td>
              <code>{d.field}</code>
              {d.note && <div className="muted small">{d.note}</div>}
            </td>
            <td className="diff-old">
              {d.from ? (
                <code>{d.from}</code>
              ) : (
                <span className="muted">not set</span>
              )}
            </td>
            <td className="diff-new">
              {d.removed ? (
                <span className="muted">unset</span>
              ) : (
                <code>{d.to}</code>
              )}
            </td>
            <td>
              <EffectBadge effect={d.effect} />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export function ConfigEditor({
  base,
  access,
  bump,
  onPlanned,
}: {
  base: string;
  access?: Access;
  bump: number;
  onPlanned: (p: Plan) => void;
}) {
  const cfg = useLoad(
    () => api<ClusterConfig>(`${base}/config`),
    `${base}#${bump}`,
  );
  const c = cfg.data;
  const [edits, setEdits] = useState<Record<string, string>>({});
  const [unset, setUnset] = useState<Set<string>>(new Set());
  const [added, setAdded] = useState<NewParam[]>([]);
  const [res, setRes] = useState<Record<ResKey, string>>({
    "requests.cpu": "",
    "requests.memory": "",
    "limits.cpu": "",
    "limits.memory": "",
  });
  const [storage, setStorage] = useState("");
  const [wal, setWal] = useState("");
  const [strategy, setStrategy] = useState("recreate");
  const [filter, setFilter] = useState("");
  const [allowUnknown, setAllowUnknown] = useState(false);
  const { busy, error, submit } = usePlanSubmit(onPlanned);

  const reset = () => {
    if (!c) return;
    setEdits({ ...c.parameters });
    setUnset(new Set());
    setAdded([]);
    setRes({
      "requests.cpu": resOf(c, "requests.cpu"),
      "requests.memory": resOf(c, "requests.memory"),
      "limits.cpu": resOf(c, "limits.cpu"),
      "limits.memory": resOf(c, "limits.memory"),
    });
    setStorage(c.storageSize ?? "");
    setWal(c.walStorageSize ?? "");
    setStrategy(c.resourcesUpdateStrategy ?? "recreate");
    setAllowUnknown(false);
  };
  useEffect(reset, [c]);

  const catalog = useMemo(
    () =>
      new Map<string, ParameterInfo>(
        (c?.catalog ?? []).map((p) => [p.name, p]),
      ),
    [c],
  );
  const restartOf = (name: string) => catalog.get(name)?.restart ?? false;

  if (!c) {
    return cfg.error ? (
      <Alert>{cfg.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading the configuration…
      </Empty>
    );
  }

  const denied =
    access?.editCluster && !access.editCluster.allowed
      ? access.editCluster
      : undefined;
  const names = Object.keys(c.parameters).sort();
  const shown = names.filter((n) => n.includes(filter.trim().toLowerCase()));

  // What would change, as the person sees it before asking the server.
  const pending: { field: string; effect: Effect }[] = [];
  for (const n of names) {
    if (unset.has(n))
      pending.push({ field: n, effect: restartOf(n) ? "restart" : "reload" });
    else if (edits[n] !== undefined && edits[n] !== c.parameters[n])
      pending.push({ field: n, effect: restartOf(n) ? "restart" : "reload" });
  }
  for (const a of added) {
    if (a.name.trim())
      pending.push({
        field: a.name.trim(),
        effect: restartOf(a.name.trim()) ? "restart" : "reload",
      });
  }
  const inPlace = strategy === "inPlace";
  if (strategy !== (c.resourcesUpdateStrategy || "recreate"))
    pending.push({ field: "resourcesUpdateStrategy", effect: "" });
  for (const [k] of RES_KEYS)
    if (res[k].trim() !== resOf(c, k))
      pending.push({
        field: "resources." + k,
        effect: inPlace ? "in-place resize" : "rolling update",
      });
  if (storage.trim() && storage.trim() !== (c.storageSize ?? ""))
    pending.push({ field: "storage.size", effect: "volume resize" });
  if (wal.trim() && wal.trim() !== (c.walStorageSize ?? ""))
    pending.push({ field: "walStorage.size", effect: "volume resize" });
  const restarts = pending.filter(
    (p) => p.effect === "restart" || p.effect === "rolling update",
  ).length;

  const send = (e: FormEvent) => {
    e.preventDefault();
    const set: Record<string, string> = {};
    for (const n of names)
      if (
        !unset.has(n) &&
        edits[n] !== undefined &&
        edits[n] !== c.parameters[n]
      )
        set[n] = edits[n];
    for (const a of added) if (a.name.trim()) set[a.name.trim()] = a.value;
    const requests: Record<string, string> = {};
    const limits: Record<string, string> = {};
    for (const [k] of RES_KEYS) {
      if (res[k].trim() === resOf(c, k)) continue;
      const [g, n] = k.split(".");
      (g === "requests" ? requests : limits)[n] = res[k].trim();
    }
    const body: Record<string, unknown> = {
      set,
      unset: [...unset],
      requests,
      limits,
      allowUnknown,
    };
    if (storage.trim() !== (c.storageSize ?? ""))
      body.storageSize = storage.trim();
    if (wal.trim() !== (c.walStorageSize ?? ""))
      body.walStorageSize = wal.trim();
    if (strategy !== (c.resourcesUpdateStrategy || "recreate"))
      body.resourcesUpdateStrategy = strategy;
    submit(`${base}/config/plan`, body);
  };

  return (
    <form className="form" onSubmit={send}>
      {denied && (
        <Alert kind="warn">
          You cannot change this cluster:{" "}
          {denied.reason ?? "Kubernetes RBAC denies patching it"}.
        </Alert>
      )}
      <section className="card">
        <div className="card-head">
          <div>
            <h2>PostgreSQL parameters</h2>
            <p className="muted">
              <code>spec.postgresql.parameters</code>, set on top of the
              operator's defaults
              {c.majorVersion ? ` · PostgreSQL ${c.majorVersion}` : ""}.
              Parameters marked <span className="pill pill-bad">restart</span>{" "}
              are read only at start: changing one restarts every instance.
            </p>
          </div>
          {names.length > 8 && (
            <input
              className="config-filter"
              placeholder="Filter"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              aria-label="Filter parameters"
            />
          )}
        </div>
        <datalist id="pg-params">
          {(c.catalog ?? [])
            .filter((p) => !p.managed && !(p.name in c.parameters))
            .map((p) => (
              <option key={p.name} value={p.name} />
            ))}
        </datalist>
        <table className="table compact config-table">
          <thead>
            <tr>
              <th>Parameter</th>
              <th>Value</th>
              <th>Change needs</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {shown.map((n) => {
              const gone = unset.has(n);
              const changed = !gone && edits[n] !== c.parameters[n];
              return (
                <tr
                  key={n}
                  className={gone ? "row-unset" : changed ? "row-changed" : ""}
                >
                  <td>
                    <code>{n}</code>
                  </td>
                  <td>
                    <input
                      value={gone ? c.parameters[n] : (edits[n] ?? "")}
                      disabled={gone || !!denied}
                      onChange={(e) =>
                        setEdits({ ...edits, [n]: e.target.value })
                      }
                      aria-label={`Value of ${n}`}
                      spellCheck={false}
                    />
                    {changed && (
                      <div className="muted small">was {c.parameters[n]}</div>
                    )}
                  </td>
                  <td>
                    {restartOf(n) ? (
                      <span className="pill pill-bad">restart</span>
                    ) : (
                      <span className="pill pill-ok">reload</span>
                    )}
                  </td>
                  <td className="row-actions">
                    <button
                      type="button"
                      className="btn btn-secondary btn-small"
                      disabled={!!denied}
                      onClick={() => {
                        const u = new Set(unset);
                        if (gone) u.delete(n);
                        else u.add(n);
                        setUnset(u);
                      }}
                    >
                      {gone ? "Keep" : "Unset"}
                    </button>
                  </td>
                </tr>
              );
            })}
            {names.length === 0 && (
              <tr>
                <td colSpan={4} className="muted">
                  None set; the operator's defaults apply.
                </td>
              </tr>
            )}
            {added.map((a, i) => {
              const info = catalog.get(a.name.trim());
              const known = !a.name.trim() || a.name.includes(".") || !!info;
              return (
                <tr key={`new-${i}`} className="row-changed">
                  <td>
                    <input
                      list="pg-params"
                      placeholder="parameter name"
                      value={a.name}
                      onChange={(e) =>
                        setAdded(
                          added.map((x, j) =>
                            j === i ? { ...x, name: e.target.value } : x,
                          ),
                        )
                      }
                      aria-label="New parameter name"
                      spellCheck={false}
                    />
                    {info?.managed && (
                      <div className="error-text small">{info.managed}</div>
                    )}
                    {!known && (
                      <div className="warn-text small">
                        Not a PostgreSQL {c.majorVersion || ""} parameter
                      </div>
                    )}
                    {a.name.trim() in c.parameters && (
                      <div className="error-text small">Already set above</div>
                    )}
                  </td>
                  <td>
                    <input
                      placeholder="value"
                      value={a.value}
                      onChange={(e) =>
                        setAdded(
                          added.map((x, j) =>
                            j === i ? { ...x, value: e.target.value } : x,
                          ),
                        )
                      }
                      aria-label="New parameter value"
                      spellCheck={false}
                    />
                  </td>
                  <td>
                    {a.name.trim() &&
                      (info?.restart ? (
                        <span className="pill pill-bad">restart</span>
                      ) : (
                        <span className="pill pill-ok">reload</span>
                      ))}
                  </td>
                  <td className="row-actions">
                    <button
                      type="button"
                      className="btn btn-secondary btn-small"
                      onClick={() => setAdded(added.filter((_, j) => j !== i))}
                    >
                      Remove
                    </button>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
        <div className="actions">
          <button
            type="button"
            className="btn btn-secondary btn-small"
            disabled={!!denied}
            onClick={() => setAdded([...added, { name: "", value: "" }])}
          >
            Add parameter
          </button>
        </div>
      </section>

      <div className="grid-2">
        <section className="card">
          <h2>CPU and memory</h2>
          <p className="muted">
            Per instance.{" "}
            {inPlace
              ? "Changes resize the running pods in place; a pod is recreated only if its node cannot fit the new size."
              : "Changing these recreates the pods one at a time (a rolling update)."}
          </p>
          <div className="row">
            {RES_KEYS.map(([k, label, hint]) => (
              <Field
                key={k}
                label={label}
                hint={
                  res[k] !== resOf(c, k)
                    ? `was ${resOf(c, k) || "not set"}`
                    : hint
                }
              >
                <input
                  value={res[k]}
                  disabled={!!denied}
                  onChange={(e) => setRes({ ...res, [k]: e.target.value })}
                  spellCheck={false}
                />
              </Field>
            ))}
          </div>
          <div className="row">
            <Field
              label="How changes reach the pods"
              hint={
                strategy !== (c.resourcesUpdateStrategy || "recreate")
                  ? `was ${c.resourcesUpdateStrategy || "recreate"}`
                  : "resourcesUpdateStrategy. In place needs CNPG 1.31 or later on Kubernetes 1.33 or later."
              }
            >
              <select
                value={strategy}
                disabled={!!denied}
                onChange={(e) => setStrategy(e.target.value)}
              >
                <option value="recreate">
                  Recreate pods one by one (rolling update)
                </option>
                <option value="inPlace">Resize running pods in place</option>
              </select>
            </Field>
          </div>
        </section>
        <section className="card">
          <h2>Volumes</h2>
          <p className="muted">
            Volumes only grow, online, if the storage class allows expansion
            {c.storageClass ? ` (data: ${c.storageClass})` : ""}.
          </p>
          <div className="row">
            <Field
              label="Data volume"
              hint={
                c.storageSize ? `now ${c.storageSize}` : "set by pvcTemplate"
              }
            >
              <input
                value={storage}
                disabled={!!denied || !c.storageSize}
                onChange={(e) => setStorage(e.target.value)}
                spellCheck={false}
              />
            </Field>
            <Field
              label="WAL volume"
              hint={
                c.walStorageSize
                  ? `now ${c.walStorageSize}`
                  : "no separate WAL volume"
              }
            >
              <input
                value={wal}
                disabled={!!denied || !c.walStorageSize}
                onChange={(e) => setWal(e.target.value)}
                spellCheck={false}
              />
            </Field>
          </div>
          <dl className="kv config-kv">
            <dt>Primary update</dt>
            <dd>
              {c.primaryUpdateStrategy}, {c.primaryUpdateMethod}
            </dd>
          </dl>
        </section>
      </div>

      <section className="card config-summary">
        {pending.length === 0 ? (
          <p className="muted">
            No changes yet. Edit a value above, then check the plan.
          </p>
        ) : (
          <p>
            <strong>
              {pending.length} change{pending.length === 1 ? "" : "s"}
            </strong>
            {restarts > 0 ? (
              <span className="error-text">
                {" "}
                · restarts every instance ({c.instances}), replicas first
              </span>
            ) : (
              <span className="muted"> · no restart</span>
            )}
            {c.primaryUpdateStrategy === "supervised" && restarts > 0 && (
              <span className="warn-text">
                {" "}
                · supervised: you finish with a switchover or primary restart
              </span>
            )}
          </p>
        )}
        {pending.some(
          (p) =>
            p.effect === "reload" &&
            !catalog.has(p.field) &&
            !p.field.includes("."),
        ) && (
          <label className="check">
            <input
              type="checkbox"
              checked={allowUnknown}
              onChange={(e) => setAllowUnknown(e.target.checked)}
            />{" "}
            Accept parameter names this PostgreSQL version does not know (an
            unknown name stops PostgreSQL from starting)
          </label>
        )}
        <div className="actions">
          <button
            type="button"
            className="btn btn-secondary"
            onClick={reset}
            disabled={pending.length === 0}
          >
            Discard edits
          </button>
        </div>
        {!denied && pending.length > 0 && <Submit busy={busy} error={error} />}
      </section>
    </form>
  );
}
