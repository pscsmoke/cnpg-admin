import { api, ApiError, loginURL, signOut, type Session } from './api'
import { AuditPage } from './Audit'
import { ClusterPage } from './ClusterPage'
import { CreateCluster } from './CreateCluster'
import { Fleet } from './Fleet'
import { useLoad } from './hooks'
import { useRoute } from './router'
import { Alert, Empty, Spinner } from './ui'

export function App() {
  const route = useRoute()
  const session = useLoad(
    () =>
      api<Session>('/api/session').catch((e) => {
        if (e instanceof ApiError && e.status === 401) return e.code === 'login' ? ('login' as const) : null
        throw e
      }),
    'session',
  )
  const data = session.data && session.data !== 'login' ? session.data : undefined

  return (
    <>
      <header className="topbar">
        <a href="#/" className="brand">
          <span className="brand-mark" aria-hidden="true">
            ◆
          </span>
          CNPG Admin
        </a>
        {data && (
          <nav className="topnav">
            <a href="#/" className={route.page !== 'audit' ? 'topnav-on' : ''}>
              Fleet
            </a>
            <a href="#/audit" className={route.page === 'audit' ? 'topnav-on' : ''}>
              Audit
            </a>
          </nav>
        )}
        {data && data.mode === 'team' && (
          <span className="topbar-meta">
            {data.contexts.length} context{data.contexts.length === 1 ? '' : 's'} · signed in as{' '}
            <span title={data.identity?.groups?.length ? `Groups: ${data.identity.groups.join(', ')}` : undefined}>
              {data.identity?.name || data.identity?.email || data.identity?.user}
            </span>{' '}
            · {data.version}{' '}
            <button type="button" className="btn btn-secondary btn-small" onClick={() => void signOut()}>
              Sign out
            </button>
          </span>
        )}
        {data && data.mode !== 'team' && (
          <span className="topbar-meta">
            {data.contexts.length} context{data.contexts.length === 1 ? '' : 's'} · acting as your kubeconfig user ·{' '}
            {data.version}
          </span>
        )}
      </header>
      {session.data === 'login' ? (
        <main className="page narrow">
          <h1>Sign in to CNPG Admin</h1>
          <p>
            This shared dashboard acts as you: every change runs with your own Kubernetes permissions and is recorded
            under your name.
          </p>
          <p>
            <a className="btn btn-primary" href={loginURL()}>
              Sign in
            </a>
          </p>
        </main>
      ) : session.data === null ? (
        <main className="page narrow">
          <h1>Open the dashboard link</h1>
          <p>
            This dashboard acts with your Kubernetes credentials, so it only answers the browser that opened the link{' '}
            <code>cnpg-admin serve</code> printed in your terminal. Open that link, including its <code>?token=</code> part.
          </p>
        </main>
      ) : session.error ? (
        <main className="page narrow">
          <Alert>{session.error}</Alert>
        </main>
      ) : !data ? (
        <Empty>
          <Spinner /> Connecting…
        </Empty>
      ) : route.page === 'audit' ? (
        <AuditPage session={data} />
      ) : route.page === 'cluster' ? (
        <ClusterPage key={`${route.context}/${route.namespace}/${route.name}`} {...route} />
      ) : route.page === 'create' ? (
        <CreateCluster contexts={data.contexts} context={route.context} />
      ) : (
        <Fleet contexts={data.contexts} />
      )}
    </>
  )
}
