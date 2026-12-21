import { useEffect, useState } from 'react'
import { toast } from '@/components/toaster'
import { api, errorText, type Plan } from './api'
import { duration } from './format'
import { DiffTable } from './Config'
import { Alert, Modal } from './ui'

// PlanDialog shows a change the API server accepted in a dry run and applies
// exactly that change once the person confirms it. Changes that drop
// something need the name typed back, as in the CLI.
export function PlanDialog({ plan, onClose, onApplied }: { plan: Plan; onClose: () => void; onApplied: () => void }) {
  const [typed, setTyped] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const [done, setDone] = useState<string>()
  // Destructive plans that are not drops (such as a failover promotion) stay red but say Apply.
  const drop = plan.destructive && plan.title.startsWith('Drop')
  const create = plan.kind === 'cluster.create'
  const [left, setLeft] = useState(() => Date.parse(plan.expiresAt) - Date.now())

  useEffect(() => {
    const t = window.setInterval(() => setLeft(Date.parse(plan.expiresAt) - Date.now()), 1000)
    return () => window.clearInterval(t)
  }, [plan.expiresAt])

  const expired = left <= 0 && !done
  const needsTyping = !!plan.confirm
  const confirmed = !needsTyping || typed === plan.confirm

  const cancel = () => {
    if (!done) {
      // Forget the plan on the server; ignore failures, it expires anyway.
      api(`/api/plans/${plan.id}`, { method: 'DELETE' }).catch(() => {})
    }
    if (done) onApplied()
    onClose()
  }

  const apply = async () => {
    setBusy(true)
    setError(undefined)
    try {
      const res = await api<{ message: string }>(`/api/plans/${plan.id}/apply`, { method: 'POST', body: { confirm: typed } })
      setDone(res.message)
      toast(`${plan.title}: applied`, { description: res.message })
    } catch (e) {
      setError(errorText(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal title={plan.title} onClose={cancel} wide>
      {done ? (
        <>
          <Alert kind="ok">{done}</Alert>
          <div className="actions">
            <button type="button" className="btn btn-primary" onClick={cancel}>
              Close
            </button>
          </div>
        </>
      ) : (
        <>
          <p className="checked">
            <span className="pill pill-ok">Dry run passed</span> The API server and its admission webhooks checked this
            change. Nothing has changed yet.
          </p>
          <dl className="kv">
            <dt>Context</dt>
            <dd>{plan.context}</dd>
            {plan.details.map((d) => (
              <div key={d.label} className="kv-row">
                <dt>{d.label}</dt>
                <dd>{d.value}</dd>
              </div>
            ))}
          </dl>
          {plan.diff && plan.diff.length > 0 && (
            <>
              <h3>Changes</h3>
              <DiffTable diff={plan.diff} />
            </>
          )}
          <h3>API calls</h3>
          <ol className="steps">
            {plan.steps.map((s, i) => (
              <li key={i}>
                <code>
                  {s.verb} {s.kind} {s.namespace}/{s.name}
                </code>
                <span className="muted"> {s.why}</span>
              </li>
            ))}
          </ol>
          {plan.warnings.length > 0 && (
            <Alert kind="warn">
              <ul className="plain">
                {plan.warnings.map((w) => (
                  <li key={w}>{w}</li>
                ))}
              </ul>
            </Alert>
          )}
          {plan.manifest && (
            <details className="manifest">
              <summary>Manifest (YAML)</summary>
              <pre>{plan.manifest}</pre>
            </details>
          )}
          {needsTyping && (
            <label className="field confirm">
              <span className="field-label">
                Type <code>{plan.confirm}</code> to {drop ? 'drop it' : create ? 'create it' : plan.kind === 'cluster.delete' ? 'delete it' : 'go ahead'}
              </span>
              <input
                value={typed}
                onChange={(e) => setTyped(e.target.value)}
                autoComplete="off"
                spellCheck={false}
                onKeyDown={(e) => e.key === 'Enter' && confirmed && !expired && !busy && apply()}
              />
            </label>
          )}
          {error && <Alert>{error}</Alert>}
          {expired && <Alert kind="warn">This plan expired. Close it and check the change again.</Alert>}
          <div className="actions">
            <span className="muted">{expired ? '' : `Valid for ${duration(left)}`}</span>
            <button type="button" className="btn btn-secondary" onClick={cancel}>
              Cancel
            </button>
            <button
              type="button"
              className={`btn ${plan.destructive ? 'btn-danger' : 'btn-primary'}`}
              disabled={!confirmed || expired || busy}
              onClick={apply}
            >
              {busy ? 'Applying…' : drop ? 'Drop' : create ? 'Create' : 'Apply'}
            </button>
          </div>
        </>
      )}
    </Modal>
  )
}
