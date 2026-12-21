import type { ReactNode } from 'react'
import { Database as DatabaseIcon } from 'lucide-react'
import { api, ApiError, loginURL, type Session } from './api'
import { AuditPage } from './Audit'
import { ClusterPage } from './ClusterPage'
import { CreateCluster } from './CreateCluster'
import { Fleet } from './Fleet'
import { OperatorPage } from './Extras'
import { useLoad } from './hooks'
import { useRoute } from './router'
import { Shell } from './Shell'
import { Alert, Empty, Spinner } from './ui'
import { Button } from '@/components/ui/button'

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

  const page = !data ? null : route.page === 'audit' ? (
    <AuditPage session={data} />
  ) : route.page === 'cluster' ? (
    <ClusterPage key={`${route.context}/${route.namespace}/${route.name}`} {...route} />
  ) : route.page === 'operator' ? (
    <OperatorPage contexts={data.contexts} />
  ) : route.page === 'create' ? (
    <CreateCluster contexts={data.contexts} context={route.context} />
  ) : (
    <Fleet contexts={data.contexts} />
  )

  if (data) {
    return (
      <Shell session={data} route={route}>
        {page}
      </Shell>
    )
  }
  return (
    <div className="bg-background flex min-h-svh items-start justify-center px-4 pt-[12vh]">
      {session.data === 'login' ? (
        <SignedOut title="Sign in to CNPG Admin">
          <p>
            This shared dashboard acts as you: every change runs with your own Kubernetes permissions and is recorded
            under your name.
          </p>
          <Button asChild className="mt-2 w-full">
            <a href={loginURL()}>Sign in</a>
          </Button>
        </SignedOut>
      ) : session.data === null ? (
        <SignedOut title="Open the dashboard link">
          <p>
            This dashboard acts with your Kubernetes credentials, so it only answers the browser that opened the link{' '}
            <code>cnpg-admin serve</code> printed in your terminal. Open that link, including its <code>?token=</code> part.
          </p>
        </SignedOut>
      ) : session.error ? (
        <SignedOut title="Cannot reach the dashboard">
          <Alert>{session.error}</Alert>
        </SignedOut>
      ) : (
        <Empty>
          <Spinner /> Connecting…
        </Empty>
      )}
    </div>
  )
}

function SignedOut({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="bg-card w-full max-w-md rounded-xl border p-6 shadow-sm">
      <div className="mb-4 flex items-center gap-2.5 font-semibold">
        <span className="bg-primary text-primary-foreground flex size-8 items-center justify-center rounded-lg">
          <DatabaseIcon className="size-4" />
        </span>
        CNPG Admin
      </div>
      <h1 className="mb-2 text-xl font-semibold">{title}</h1>
      <div className="text-muted-foreground flex flex-col gap-3 text-sm">{children}</div>
    </section>
  )
}
