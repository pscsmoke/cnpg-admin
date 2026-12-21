import { useEffect, useState } from 'react'
import { CheckCircle2, Info, X, XCircle } from 'lucide-react'
import { cn } from '@/lib/utils'

// A small toast stack in the style of shadcn's Sonner. Sonner itself injects
// a <style> element, which the dashboard's Content-Security-Policy
// (style-src 'self') blocks, so this keeps the look with plain components.

export type ToastTone = 'success' | 'error' | 'info'
interface Toast {
  id: number
  tone: ToastTone
  title: string
  description?: string
}

let next = 1
let toasts: Toast[] = []
const listeners = new Set<(t: Toast[]) => void>()
const emit = () => listeners.forEach((l) => l(toasts))

export function dismiss(id: number) {
  toasts = toasts.filter((t) => t.id !== id)
  emit()
}

export function toast(title: string, opts: { description?: string; tone?: ToastTone } = {}) {
  const t: Toast = { id: next++, tone: opts.tone ?? 'success', title, description: opts.description }
  toasts = [...toasts, t].slice(-4)
  emit()
  window.setTimeout(() => dismiss(t.id), t.tone === 'error' ? 10000 : 5000)
}

const icons = { success: CheckCircle2, error: XCircle, info: Info }
const tones = { success: 'text-success', error: 'text-destructive', info: 'text-info' }

export function Toaster() {
  const [list, setList] = useState(toasts)
  useEffect(() => {
    listeners.add(setList)
    return () => void listeners.delete(setList)
  }, [])
  return (
    <section aria-label="Notifications" aria-live="polite" className="pointer-events-none fixed right-4 bottom-4 z-50 flex w-[360px] max-w-[calc(100vw-2rem)] flex-col gap-2">
      {list.map((t) => {
        const Icon = icons[t.tone]
        return (
          <div
            key={t.id}
            role={t.tone === 'error' ? 'alert' : 'status'}
            className="bg-popover text-popover-foreground animate-in fade-in-0 slide-in-from-bottom-2 pointer-events-auto flex items-start gap-3 rounded-lg border p-3.5 text-sm shadow-lg"
          >
            <Icon className={cn('mt-0.5 size-4 shrink-0', tones[t.tone])} aria-hidden="true" />
            <div className="min-w-0 flex-1">
              <div className="font-medium">{t.title}</div>
              {t.description && <div className="text-muted-foreground mt-0.5 text-[13px] break-words">{t.description}</div>}
            </div>
            <button type="button" aria-label="Dismiss" onClick={() => dismiss(t.id)} className="text-muted-foreground hover:text-foreground -m-1 rounded p-1">
              <X className="size-4" />
            </button>
          </div>
        )
      })}
    </section>
  )
}
