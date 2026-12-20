import { useCallback, useEffect, useRef, useState } from 'react'
import { errorText } from './api'

export interface Loaded<T> {
  data?: T
  error?: string
  loading: boolean
  reload: () => void
}

// useLoad runs load now, whenever key changes, on reload(), and every
// refreshMs if set. A failed refresh keeps the last data and sets error.
export function useLoad<T>(load: () => Promise<T>, key: string, refreshMs = 0): Loaded<T> {
  const [state, setState] = useState<{ data?: T; error?: string; loading: boolean }>({ loading: true })
  const loadRef = useRef(load)
  loadRef.current = load
  const seq = useRef(0)

  const run = useCallback(() => {
    const n = ++seq.current
    setState((s) => ({ ...s, loading: true }))
    loadRef.current().then(
      (data) => n === seq.current && setState({ data, loading: false }),
      (e) => n === seq.current && setState((s) => ({ data: s.data, error: errorText(e), loading: false })),
    )
  }, [])

  useEffect(() => {
    setState({ loading: true })
    run()
  }, [key, run])

  useEffect(() => {
    if (!refreshMs) return
    const t = window.setInterval(() => {
      if (document.visibilityState === 'visible') run()
    }, refreshMs)
    return () => window.clearInterval(t)
  }, [refreshMs, key, run])

  return { ...state, reload: run }
}
