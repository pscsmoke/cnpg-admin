import { useState, type FormEvent } from "react";
import {
  api,
  errorText,
  type Access,
  type Plan,
  type ServiceSet,
  type ServiceStatus,
} from "./api";
import { Submit, usePlanSubmit } from "./Forms";
import { splitList } from "./format";
import { useLoad } from "./hooks";
import { ActionButton, Alert, Empty, Field, Spinner } from "./ui";

// How clients reach the cluster (spec.managed.services): the default rw, r
// and ro Services, and additional ones such as a LoadBalancer. The forms
// only plan; the plan dialog asks before anything changes.

const SELECTOR_WORDS: Record<string, string> = {
  rw: "primary",
  r: "any instance",
  ro: "replicas",
};

function state(s: ServiceStatus) {
  if (!s.enabled) return "turned off";
  if (s.pending) return "waiting for an address";
  if (!s.exists) return "not created yet";
  return "ok";
}

export function ServicesCard({
  base,
  cluster,
  access,
  bump,
  onPlanned,
}: {
  base: string;
  cluster: string;
  access?: Access;
  bump: number;
  onPlanned: (p: Plan) => void;
}) {
  const info = useLoad(
    () => api<ServiceSet>(`${base}/services`),
    `${base}#${bump}`,
  );
  const [adding, setAdding] = useState<ServiceStatus | "new">();
  const [error, setError] = useState<string>();
  const plan = async (body: Record<string, unknown>) => {
    setError(undefined);
    try {
      onPlanned(
        await api<Plan>(`${base}/services/plan`, { method: "POST", body }),
      );
    } catch (e) {
      setError(errorText(e));
    }
  };
  const s = info.data;
  if (!s) {
    return info.error ? (
      <Alert>{info.error}</Alert>
    ) : (
      <Empty>
        <Spinner /> Reading Services…
      </Empty>
    );
  }
  const edit = access?.editCluster;
  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Services</h2>
          <p className="muted">
            How clients reach the cluster (<code>spec.managed.services</code>).
            The operator creates and updates the Services.
          </p>
        </div>
        <ActionButton access={edit} onClick={() => setAdding("new")}>
          Add Service…
        </ActionButton>
      </div>
      {(s.warnings ?? []).map((w) => (
        <Alert key={w} kind="warn">
          {w}
        </Alert>
      ))}
      {error && <Alert>{error}</Alert>}
      <table className="table compact">
        <thead>
          <tr>
            <th>Name</th>
            <th>Sends clients to</th>
            <th>Type</th>
            <th>State</th>
            <th>Addresses</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {s.services.map((v) => (
            <tr key={v.name}>
              <td className="mono">
                {v.name}
                {v.default && <span className="muted"> (default)</span>}
              </td>
              <td>{SELECTOR_WORDS[v.selector] ?? v.selector}</td>
              <td>{v.type || "—"}</td>
              <td>{state(v)}</td>
              <td className="mono small">
                {(v.addresses ?? []).join(", ") || "—"}
              </td>
              <td className="right">
                {v.default && v.selector !== "rw" && (
                  <ActionButton
                    small
                    access={edit}
                    danger={v.enabled}
                    onClick={() =>
                      plan({
                        action: v.enabled ? "disable" : "enable",
                        name: v.selector,
                      })
                    }
                  >
                    {v.enabled ? "Turn off…" : "Turn on…"}
                  </ActionButton>
                )}
                {!v.default && (
                  <>
                    <ActionButton
                      small
                      access={edit}
                      onClick={() => setAdding(v)}
                    >
                      Edit…
                    </ActionButton>{" "}
                    <ActionButton
                      small
                      danger
                      access={edit}
                      onClick={() => plan({ action: "remove", name: v.name })}
                    >
                      Remove…
                    </ActionButton>
                  </>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {adding && (
        <ServiceForm
          key={adding === "new" ? "new" : adding.name}
          base={base}
          cluster={cluster}
          edit={adding === "new" ? undefined : adding}
          onPlanned={onPlanned}
          onCancel={() => setAdding(undefined)}
        />
      )}
    </section>
  );
}

function ServiceForm({
  base,
  cluster,
  edit,
  onPlanned,
  onCancel,
}: {
  base: string;
  cluster: string;
  edit?: ServiceStatus;
  onPlanned: (p: Plan) => void;
  onCancel: () => void;
}) {
  const [name, setName] = useState(edit?.name ?? `${cluster}-ext`);
  const [selector, setSelector] = useState(edit?.selector ?? "rw");
  const [type, setType] = useState(edit?.type || "LoadBalancer");
  const [ranges, setRanges] = useState((edit?.sourceRanges ?? []).join(", "));
  const [annotations, setAnnotations] = useState(
    Object.entries(edit?.annotations ?? {})
      .map(([k, v]) => `${k}=${v}`)
      .join("\n"),
  );
  const [strategy, setStrategy] = useState(edit?.updateStrategy || "patch");
  const { busy, error, submit } = usePlanSubmit(onPlanned);
  const send = (e: FormEvent) => {
    e.preventDefault();
    const ann: Record<string, string> = {};
    for (const line of annotations.split("\n")) {
      const t = line.trim();
      if (!t) continue;
      const i = t.indexOf("=");
      if (i > 0) ann[t.slice(0, i).trim()] = t.slice(i + 1).trim();
    }
    submit(`${base}/services/plan`, {
      action: "add",
      name,
      selector,
      type,
      sourceRanges: type === "LoadBalancer" ? splitList(ranges) : [],
      annotations: ann,
      updateStrategy: strategy,
    });
  };
  return (
    <form className="form" onSubmit={send}>
      <h3>{edit ? `Change ${edit.name}` : "Add a Service"}</h3>
      <div className="grid-2">
        <Field label="Name">
          <input
            className="mono"
            value={name}
            onChange={(e) => setName(e.target.value)}
            disabled={!!edit}
            required
            spellCheck={false}
          />
        </Field>
        <Field label="Sends clients to">
          <select
            value={selector}
            onChange={(e) => setSelector(e.target.value as "rw" | "r" | "ro")}
          >
            <option value="rw">the primary (rw)</option>
            <option value="r">any instance (r)</option>
            <option value="ro">replicas only (ro)</option>
          </select>
        </Field>
        <Field label="Type">
          <select value={type} onChange={(e) => setType(e.target.value)}>
            <option>LoadBalancer</option>
            <option>NodePort</option>
            <option>ClusterIP</option>
          </select>
        </Field>
        <Field
          label="Update strategy"
          hint="Replace recreates the Service on every change."
        >
          <select
            value={strategy}
            onChange={(e) => setStrategy(e.target.value)}
          >
            <option value="patch">patch</option>
            <option value="replace">replace</option>
          </select>
        </Field>
      </div>
      {type === "LoadBalancer" && (
        <Field
          label="Client networks (source ranges)"
          hint="Comma-separated CIDRs, such as 203.0.113.0/24. Empty accepts any client that can reach the load balancer."
        >
          <input
            className="mono"
            value={ranges}
            onChange={(e) => setRanges(e.target.value)}
            spellCheck={false}
          />
        </Field>
      )}
      <Field
        label="Annotations"
        hint="One key=value per line. For a private load balancer: service.beta.kubernetes.io/azure-load-balancer-internal=true (AKS), service.beta.kubernetes.io/aws-load-balancer-scheme=internal (EKS), networking.gke.io/load-balancer-type=Internal (GKE)."
      >
        <textarea
          className="mono"
          rows={3}
          value={annotations}
          onChange={(e) => setAnnotations(e.target.value)}
          spellCheck={false}
        />
      </Field>
      <Submit busy={busy} error={error} />
      <div className="actions">
        <button type="button" className="btn btn-secondary" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  );
}
