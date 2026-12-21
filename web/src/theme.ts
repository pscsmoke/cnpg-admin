import { useEffect, useState } from 'react'

// The colour theme: light, dark, or follow the system setting. The choice
// is kept in localStorage and applied as the .dark class on <html>.
export type Theme = 'light' | 'dark' | 'system'

const KEY = 'cnpg-admin.theme'
const media = () => window.matchMedia('(prefers-color-scheme: dark)')

export function storedTheme(): Theme {
  const v = localStorage.getItem(KEY)
  return v === 'light' || v === 'dark' ? v : 'system'
}

export function applyTheme(t: Theme) {
  const dark = t === 'dark' || (t === 'system' && media().matches)
  document.documentElement.classList.toggle('dark', dark)
}

export function useTheme(): [Theme, (t: Theme) => void] {
  const [theme, setTheme] = useState<Theme>(storedTheme)
  useEffect(() => {
    applyTheme(theme)
    if (theme !== 'system') return
    const m = media()
    const on = () => applyTheme('system')
    m.addEventListener('change', on)
    return () => m.removeEventListener('change', on)
  }, [theme])
  const set = (t: Theme) => {
    if (t === 'system') localStorage.removeItem(KEY)
    else localStorage.setItem(KEY, t)
    setTheme(t)
  }
  return [theme, set]
}
