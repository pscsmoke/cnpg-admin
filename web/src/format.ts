export function ago(iso?: string, now = Date.now()): string {
  if (!iso) return '–'
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return '–'
  return duration(now - t)
}

export function duration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  const h = Math.floor(m / 60)
  if (h < 48) return `${h}h`
  return `${Math.floor(h / 24)}d`
}

export function when(iso?: string): string {
  if (!iso) return '–'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '–'
  return d.toLocaleString()
}

// Short image name: ghcr.io/cloudnative-pg/postgresql:17.2 -> postgresql:17.2
export function shortImage(image: string): string {
  if (!image) return '–'
  const i = image.lastIndexOf('/')
  return i >= 0 ? image.slice(i + 1) : image
}

export function splitList(s: string): string[] {
  return s.split(',').map((x) => x.trim()).filter(Boolean)
}

// Converts a datetime-local value to RFC 3339 with this browser's offset,
// so the person picks a time in their own zone.
export function localToRFC3339(v: string): string {
  if (!v) return ''
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return v
  const off = -d.getTimezoneOffset()
  const sign = off >= 0 ? '+' : '-'
  const pad = (n: number) => String(Math.floor(Math.abs(n))).padStart(2, '0')
  const base = v.length === 16 ? v + ':00' : v
  return `${base}${sign}${pad(off / 60)}:${pad(off % 60)}`
}
