import { useEffect, useMemo, useState } from "react";
import {
  api,
  errorText,
  type MonitoringCheck,
  type MonitoringRequest,
  type MonitoringSetupView,
  type MonitoringTarget,
  type Plan,
} from "./api";
import { usePlanSubmit } from "./Forms";
import { Alert, Field, Spinner } from "./ui";

// The card under the Metrics tab that writes the PodMonitor or Collector
// which gets this cluster's metrics into a backend, and checks that they
// arrive where cnpg-admin reads them.

const TARGETS: Record<MonitoringTarget, { label: string; help: string }> = {
  podmonitor: {
    label: "Prometheus Operator",
    help: "A PodMonitor for kube-prometheus-stack and other Prometheus Operator installs.",
  },
  azure: {
    label: "AKS (Azure Monitor)",
    help: "A PodMonitor for the AKS Azure Monitor metrics add-on (azmonitoring.coreos.com).",
  },
  otel: {
    label: "OpenTelemetry Collector",
    help: "A Collector that scrapes the cluster and remote-writes to Prometheus or Amazon Managed Prometheus (EKS).",
  },
  "scrape-config": {
    label: "Prometheus scrape config",
    help: "A scrape_configs block for a Prometheus without the operator, or an AMP managed scraper.",
  },
};

function labelText(l?: Record<string, string>): string {
  return Object.entries(l ?? {})
    .map(([k, v]) => `${k}=${v}`)
    .join(", ");
}

function parseLabels(s: string): Record<string, string> | string {
  const out: Record<string, string> = {};
  for (const part of s
    .split(",")
    .map((x) => x.trim())
    .filter(Boolean)) {
    const i = part.indexOf("=");
    if (i <= 0) return `"${part}" is not KEY=VALUE`;
    out[part.slice(0, i).trim()] = part.slice(i + 1).trim();
  }
  return out;
}

export function MonitoringCard({
  base,
  onPlanned,
}: {
  base: string;
  onPlanned: (p: Plan) => void;
}) {
  const [target, setTarget] = useState<MonitoringTarget>();
  const [detected, setDetected] = useState<MonitoringTarget>();
  const [labels, setLabels] = useState("");
  const [remoteWrite, setRemoteWrite] = useState("");
  const [roleArn, setRoleArn] = useState("");
  const [collectorNamespace, setCollectorNamespace] =
    useState("cnpg-monitoring");
  const [volumeStats, setVolumeStats] = useState(false);
  const [view, setView] = useState<MonitoringSetupView>();
  const [loadError, setLoadError] = useState<string>();
  const [copied, setCopied] = useState(false);
  const { busy, error: planError, submit } = usePlanSubmit(onPlanned);

  const parsed = useMemo(() => parseLabels(labels), [labels]);
  const req = useMemo<MonitoringRequest | undefined>(() => {
    if (typeof parsed === "string") return undefined;
    const r: MonitoringRequest = { target, labels: parsed };
    if (target === "otel")
      Object.assign(r, {
        remoteWrite,
        roleArn,
        collectorNamespace,
        volumeStats,
      });
    return r;
  }, [target, parsed, remoteWrite, roleArn, collectorNamespace, volumeStats]);

  // Preview after each change, a moment after typing stops.
  useEffect(() => {
    if (!req) return;
    let stop = false;
    const t = window.setTimeout(
      () => {
        api<MonitoringSetupView>(`${base}/monitoring/setup`, {
          method: "POST",
          body: req,
        }).then(
          (v) => {
            if (stop) return;
            setLoadError(undefined);
            setView(v);
            if (!target && v.setup) {
              // First answer: take the detected target and the labels the
              // Prometheus Operator selects PodMonitors by.
              setDetected(v.setup.target);
              setTarget(v.setup.target);
              if (v.environment.selectorLabels)
                setLabels(labelText(v.environment.selectorLabels));
            }
          },
          (e) => !stop && setLoadError(errorText(e)),
        );
      },
      target ? 400 : 0,
    );
    return () => {
      stop = true;
      window.clearTimeout(t);
    };
  }, [base, req, target]);

  const setup = view?.setup;
  const file = setup?.files[0];
  const canApply = !!setup && target !== "scrape-config";

  const copy = async () => {
    if (!file) return;
    await navigator.clipboard.writeText(file.content);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  };
  const download = () => {
    if (!file) return;
    const a = document.createElement("a");
    a.href = URL.createObjectURL(
      new Blob([file.content], { type: "application/yaml" }),
    );
    a.download = file.name;
    a.click();
    URL.revokeObjectURL(a.href);
  };

  return (
    <section className="card">
      <div className="card-head">
        <div>
          <h2>Send metrics to a backend</h2>
          <p className="muted">
            Write what gets this cluster's metrics into Prometheus, Azure
            Monitor or Amazon Managed Prometheus, with the namespace and pod
            labels cnpg-admin reads them by. Then point cnpg-admin at the
            backend for longer history.
          </p>
        </div>
      </div>
      <CheckPanel base={base} />
      {loadError && <Alert>{loadError}</Alert>}
      {!view && !loadError ? (
        <p className="muted">
          <Spinner /> Looking at what this Kubernetes cluster runs…
        </p>
      ) : (
        <>
          <div className="chips" role="radiogroup" aria-label="Target">
            {(view?.targets ?? []).map((t) => (
              <button
                key={t}
                type="button"
                role="radio"
                aria-checked={target === t}
                className={`chip ${target === t ? "chip-on" : ""}`}
                onClick={() => {
                  setTarget(t);
                  // Selector labels are for the Prometheus Operator only.
                  setLabels(
                    t === "podmonitor"
                      ? labelText(view?.environment.selectorLabels)
                      : "",
                  );
                }}
              >
                {TARGETS[t].label}
                {t === detected ? " (detected)" : ""}
              </button>
            ))}
          </div>
          {target && <p className="muted">{TARGETS[target].help}</p>}
          <div className="form-grid">
            {target === "otel" && (
              <>
                <Field
                  label="Remote-write URL"
                  hint="Prometheus: …/api/v1/write. Amazon Managed Prometheus: …/workspaces/ID/api/v1/remote_write."
                >
                  <input
                    value={remoteWrite}
                    onChange={(e) => setRemoteWrite(e.target.value)}
                    placeholder="https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-…/api/v1/remote_write"
                  />
                </Field>
                {remoteWrite.includes("amazonaws.com") && (
                  <Field
                    label="IAM role ARN (IRSA)"
                    hint="Optional. Without it, give the Collector's ServiceAccount aps:RemoteWrite through EKS Pod Identity."
                  >
                    <input
                      value={roleArn}
                      onChange={(e) => setRoleArn(e.target.value)}
                      placeholder="arn:aws:iam::123456789012:role/cnpg-otel"
                    />
                  </Field>
                )}
                <Field label="Collector namespace">
                  <input
                    value={collectorNamespace}
                    onChange={(e) => setCollectorNamespace(e.target.value)}
                  />
                </Field>
                <label className="check">
                  <input
                    type="checkbox"
                    checked={volumeStats}
                    onChange={(e) => setVolumeStats(e.target.checked)}
                  />{" "}
                  Also collect kubelet volume stats (grants get on nodes/proxy)
                </label>
              </>
            )}
            {target !== "scrape-config" && (
              <Field
                label="Labels"
                hint={
                  typeof parsed === "string"
                    ? parsed
                    : "KEY=VALUE, comma-separated; on every object, such as the label your Prometheus selects PodMonitors by."
                }
              >
                <input
                  value={labels}
                  onChange={(e) => setLabels(e.target.value)}
                  placeholder="release=kube-prometheus-stack"
                />
              </Field>
            )}
          </div>
          {view?.error && <Alert kind="info">{view.error}</Alert>}
          {setup && (
            <>
              {setup.notes.length > 0 && (
                <ul className="notes">
                  {setup.notes.map((n, i) => (
                    <li key={i}>{n}</li>
                  ))}
                </ul>
              )}
              {setup.queryUrl && (
                <p>
                  Then read the metrics with{" "}
                  <code>--metrics-url {setup.queryUrl}</code>.
                </p>
              )}
              <div className="manifest">
                <div className="toolbar">
                  <span className="mono muted">
                    {file?.name} · scrape every {setup.interval}
                  </span>
                  <button type="button" className="btn btn-secondary" onClick={copy}>
                    {copied ? "Copied" : "Copy"}
                  </button>
                  <button type="button" className="btn btn-secondary" onClick={download}>
                    Download
                  </button>
                </div>
                <pre>{file?.content}</pre>
              </div>
              {planError && <Alert>{planError}</Alert>}
              {canApply && (
                <div className="actions">
                  <span className="muted">
                    Or apply it here: the API server checks it first, and
                    nothing changes until you confirm.
                  </span>
                  <button
                    type="button"
                    className="btn btn-primary"
                    disabled={busy || !req}
                    onClick={() =>
                      req && submit(`${base}/monitoring/plan`, req)
                    }
                  >
                    {busy ? "Checking…" : "Apply…"}
                  </button>
                </div>
              )}
            </>
          )}
        </>
      )}
    </section>
  );
}

function CheckPanel({ base }: { base: string }) {
  const [res, setRes] = useState<MonitoringCheck>();
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const run = () => {
    setBusy(true);
    setError(undefined);
    api<MonitoringCheck>(`${base}/monitoring/check`).then(
      (r) => {
        setRes(r);
        setBusy(false);
      },
      (e) => {
        setError(errorText(e));
        setBusy(false);
      },
    );
  };
  const backend = res && res.source.kind !== "exporter";
  return (
    <div className="check-panel">
      <div className="toolbar">
        <button type="button" className="btn btn-secondary" onClick={run} disabled={busy}>
          {busy ? "Checking…" : "Check where metrics come from"}
        </button>
        {res && (
          <span className={res.ok ? "ok-text" : "bad-text"}>
            {res.ok
              ? "✓ Every instance has metrics"
              : "✖ Some instances have no metrics"}{" "}
            in{" "}
            {res.source.kind === "exporter"
              ? "the instances' exporters"
              : res.source.url}
          </span>
        )}
      </div>
      {error && <Alert>{error}</Alert>}
      {res && (
        <>
          <table className="table compact">
            <thead>
              <tr>
                <th>Instance</th>
                <th>Metrics</th>
                <th>PostgreSQL</th>
                {backend && <th>Volume stats</th>}
              </tr>
            </thead>
            <tbody>
              {res.instances.map((i) => (
                <tr key={i.pod}>
                  <td className="mono">{i.pod}</td>
                  <td className={i.found ? "" : "bad-text"}>
                    {i.error ? "error" : i.found ? "found" : "missing"}
                  </td>
                  <td className={i.found && !i.up ? "bad-text" : ""}>
                    {!i.found ? "–" : i.up ? "up" : "down"}
                  </td>
                  {backend && (
                    <td className={i.volume ? "" : "muted"}>
                      {i.volume ? "found" : "missing"}
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
          {[...new Set(res.instances.map((i) => i.error).filter(Boolean))].map(
            (e) => (
              <Alert key={e}>{e}</Alert>
            ),
          )}
          {res.hints.map((h, i) => (
            <Alert kind="info" key={i}>
              {h}
            </Alert>
          ))}
        </>
      )}
    </div>
  );
}
