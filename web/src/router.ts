import { useEffect, useState } from 'react'

// Routes live in the URL hash, so the Go server serves one page and a
// reload keeps the view:
//   #/                                    fleet
//   #/cluster/CTX/NS/NAME[/TAB]           cluster detail
//   #/new[/CTX]                           new cluster wizard
//   #/audit                               admin audit log
//   #/operator                            CloudNativePG operator

export type Route =
  | { page: 'fleet' }
  | { page: 'cluster'; context: string; namespace: string; name: string; tab: string }
  | { page: 'create'; context?: string }
  | { page: 'audit' }
  | { page: 'operator' }

export function parse(hash: string): Route {
  const parts = hash.replace(/^#\/?/, '').split('/').filter(Boolean).map(decodeURIComponent)
  if (parts[0] === 'cluster' && parts.length >= 4) {
    return { page: 'cluster', context: parts[1], namespace: parts[2], name: parts[3], tab: parts[4] ?? 'overview' }
  }
  if (parts[0] === 'new') return { page: 'create', context: parts[1] }
  if (parts[0] === 'audit') return { page: 'audit' }
  if (parts[0] === 'operator') return { page: 'operator' }
  return { page: 'fleet' }
}

export function href(r: Route): string {
  if (r.page === 'cluster') {
    const seg = [r.context, r.namespace, r.name].map(encodeURIComponent).join('/')
    return `#/cluster/${seg}${r.tab && r.tab !== 'overview' ? '/' + r.tab : ''}`
  }
  if (r.page === 'create') return r.context ? `#/new/${encodeURIComponent(r.context)}` : '#/new'
  if (r.page === 'audit') return '#/audit'
  if (r.page === 'operator') return '#/operator'
  return '#/'
}

export function useRoute(): Route {
  const [route, setRoute] = useState(() => parse(window.location.hash))
  useEffect(() => {
    const on = () => setRoute(parse(window.location.hash))
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, [])
  return route
}
