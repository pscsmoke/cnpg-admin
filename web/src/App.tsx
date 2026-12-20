import { api, ApiError, type Session } from './api'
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
        if (e instanceof ApiError && e.status === 401) return null
        throw e
      }),
    'session',
  )

  return (
    <>
      <header className="topbar">
        <a href="#/" className="brand">
          <span className="brand-mark" aria-hidden="true">
            ◆
          </span>
          CNPG Admin
        </a>
        {session.data && (
          <nav className="topnav">
            <a href="#/" className={route.page !== 'audit' ? 'topnav-on' : ''}>
              Fleet
            </a>
            <a href="#/audit" className={route.page === 'audit' ? 'topnav-on' : ''}>
              Audit
            </a>
          </nav>
        )}
        {session.data && (
          <span className="topbar-meta">
            {session.data.contexts.length} context{session.data.contexts.length === 1 ? '' : 's'} · acting as your kubeconfig
            user · {session.data.version}
          </span>
        )}
      </header>
      {session.data === null ? (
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
      ) : !session.data ? (
        <Empty>
          <Spinner /> Connecting…
        </Empty>
      ) : route.page === 'audit' ? (
        <AuditPage session={session.data} />
      ) : route.page === 'cluster' ? (
        <ClusterPage key={`${route.context}/${route.namespace}/${route.name}`} {...route} />
      ) : route.page === 'create' ? (
        <CreateCluster contexts={session.data.contexts} context={route.context} />
      ) : (
        <Fleet contexts={session.data.contexts} />
      )}
    </>
  )
}
