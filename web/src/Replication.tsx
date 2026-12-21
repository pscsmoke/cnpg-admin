import type { Access, ClusterDetail, FailoverQuorum, Replication } from './api'
import { ago, when } from './format'
import { ActionButton, Alert, Empty, ReplicationBadge, Status } from './ui'

export function bytes(n: number): string {
  if (n < 1024) return `${n} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(1)} ${units[i]}`
}

function syncWords(r: Replication): string {
  const s = r.sync
  if (!s) return 'Asynchronous'
  const m = s.method === 'first' ? `priority: the first ${s.number}` : `quorum: any ${s.number}`
  return `Synchronous, ${m}${s.dataDurability ? ` · data durability ${s.dataDurability}` : ''}`
}

// ReplicationCard shows whether a standby can take over from the primary:
// instances that diverged from the primary's timeline and, when it is on,
// the failover quorum check (R + W > N).
export function ReplicationCard({ d, access, onDestroy }: { d: ClusterDetail; access?: Access; onDestroy: (instance: string) => void }) {
  const r = d.replication
  if (!r) return null
  return (
    <section className="card" id="replication">
      <h2>
        Failover readiness <ReplicationBadge r={r} />
      </h2>
      <dl className="kv">
        <dt>Replication</dt>
        <dd>{syncWords(r)}</dd>
        <dt>Failover quorum</dt>
        <dd>
          {r.quorum ? (
            r.quorum.error ? (
              <span>Could not read the FailoverQuorum: {r.quorum.error}</span>
            ) : (
              r.quorum.verdict
            )
          ) : (
            <span className="muted">
              Off. The operator fails over to the most advanced standby without checking that it holds every committed transaction. Turn it on
              with <code>spec.postgresql.synchronous.failoverQuorum: true</code>.
            </span>
          )}
        </dd>
      </dl>
      {r.quorum && r.quorum.found && !r.quorum.empty && <QuorumView q={r.quorum} primary={d.primary} />}

      <h3>Diverged instances</h3>
      {r.noPromotable && <Alert>No instance can replace the primary: every active standby diverged from its timeline.</Alert>}
      {r.diverged.length === 0 ? (
        <Empty>None. Every standby is on the primary's timeline, as far as the operator knows.</Empty>
      ) : (
        <>
          <table className="table compact">
            <thead>
              <tr>
                <th>Instance</th>
                <th>Timelines</th>
                <th>Fork LSN</th>
                <th>Replayed to</th>
                <th>Past the fork</th>
                <th>Detected</th>
                <th>State</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {r.diverged.map((v) => (
                <tr key={v.instance}>
                  <td className="mono">{v.instance}</td>
                  <td title="Its timeline → the primary's timeline it could not switch to">
                    {v.timeline} → {v.primaryTimeline}
                  </td>
                  <td className="mono">{v.forkLSN || <span className="muted" title="Its timeline is not an ancestor of the primary's">none</span>}</td>
                  <td className="mono">{v.replayLSN}</td>
                  <td>{v.extraWALBytes >= 0 ? bytes(v.extraWALBytes) : '–'}</td>
                  <td title={when(v.detectedAt)}>{v.detectedAt ? `${ago(v.detectedAt)} ago` : '–'}</td>
                  <td>
                    <Status value={v.parked ? 'fenced' : 'diverged'} />
                    {v.parked && <div className="sub">parked, PVC recorded</div>}
                  </td>
                  <td className="right">
                    <ActionButton small danger access={access?.destroyInstance} onClick={() => onDestroy(v.instance)}>
                      Rebuild…
                    </ActionButton>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <Alert kind="info">
            A diverged instance replayed WAL the primary never had, so it cannot follow the primary again and is never promoted. The
            operator keeps it fenced. To get the standby back, rebuild it from the primary: Rebuild… destroys the instance and its
            volumes, and the operator clones a new one (the same as <code>kubectl cnpg destroy</code>). If the transactions past
            the fork matter, copy them out of its <code>pg_wal</code> first.
          </Alert>
        </>
      )}
    </section>
  )
}

function QuorumView({ q, primary }: { q: FailoverQuorum; primary: string }) {
  return (
    <>
      <div className="quorum">
        <QuorumNumber label="N" value={q.n} hint="potentially synchronous standbys" />
        <QuorumNumber label="W" value={q.w} hint="standbys each commit waits for" />
        <QuorumNumber label="R" value={q.r} hint="of the N, promotable now" warn={!q.failoverAllowed} />
        <div className={`quorum-verdict ${q.failoverAllowed ? 'ok' : 'bad'}`}>
          <strong>
            {q.r} + {q.w} {q.failoverAllowed ? '>' : '≤'} {q.n}
          </strong>
          <span>
            {q.failoverAllowed
              ? q.spare > 0
                ? `Failover allowed. ${q.spare} more standby${q.spare === 1 ? '' : 's'} can be lost before it is blocked.`
                : 'Failover allowed. Losing one more standby blocks it.'
              : 'Automatic failover is blocked. kubectl cnpg promote overrides it, at the risk of losing committed data.'}
          </span>
        </div>
      </div>
      {q.stale && (
        <Alert kind="warn">
          Written by {q.primary}, not the current primary {primary}. The operator resets it after a promotion and the new primary fills it
          in again.
        </Alert>
      )}
      <table className="table compact">
        <thead>
          <tr>
            <th>Standby ({q.method === 'first' ? 'priority' : 'quorum'} list)</th>
            <th>Counts in R</th>
            <th>Why not</th>
          </tr>
        </thead>
        <tbody>
          {q.standbys.map((s) => (
            <tr key={s.name}>
              <td className="mono">{s.name}</td>
              <td>
                <Status value={s.promotable ? 'ready' : 'no'} />
              </td>
              <td className="muted">{s.reason || '–'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  )
}

function QuorumNumber({ label, value, hint, warn }: { label: string; value: number; hint: string; warn?: boolean }) {
  return (
    <div className={`quorum-num ${warn ? 'warn' : ''}`} title={hint}>
      <span className="quorum-label">{label}</span>
      <span className="quorum-value">{value}</span>
      <span className="sub">{hint}</span>
    </div>
  )
}
