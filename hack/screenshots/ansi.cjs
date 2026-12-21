// Renders terminal captures (tmux capture-pane -e) to PNG: each <name>.ansi
// in the input directory becomes <name>.png in the output directory.
//
//   node hack/screenshots/ansi.cjs <dir with .ansi files> <output dir>
const fs = require('fs')
const path = require('path')
const { chromium } = require('playwright')

const palette16 = ['#1e1e2e', '#e5484d', '#30a46c', '#f5a524', '#3e63dd', '#ab4aba', '#12a594', '#c9ccd6',
  '#6c7086', '#ff6369', '#3dd68c', '#ffca16', '#849dff', '#d19dff', '#0ac5b3', '#ffffff']
const fg0 = '#d4d7e1'
const bg0 = '#14161c'

function xterm256(n) {
  if (n < 16) return palette16[n]
  if (n >= 232) {
    const v = 8 + (n - 232) * 10
    return `rgb(${v},${v},${v})`
  }
  n -= 16
  const c = (x) => (x === 0 ? 0 : 55 + x * 40)
  return `rgb(${c(Math.floor(n / 36))},${c(Math.floor(n / 6) % 6)},${c(n % 6)})`
}

const esc = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')

function toHTML(text) {
  let st = { fg: null, bg: null, bold: false, dim: false, italic: false, underline: false, reverse: false }
  let html = ''
  let open = false
  const span = () => {
    let fg = st.fg || fg0
    let bg = st.bg
    if (st.reverse) [fg, bg] = [bg || bg0, fg]
    const css = [`color:${fg}`]
    if (bg) css.push(`background:${bg}`)
    if (st.bold) css.push('font-weight:700')
    if (st.dim) css.push('opacity:.6')
    if (st.italic) css.push('font-style:italic')
    if (st.underline) css.push('text-decoration:underline')
    return `<span style="${css.join(';')}">`
  }
  const re = /\x1b\[([0-9;:]*)m|\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07]*\x07/g
  let last = 0
  let m
  html += span()
  open = true
  while ((m = re.exec(text))) {
    html += esc(text.slice(last, m.index))
    last = re.lastIndex
    if (m[1] === undefined) continue
    const p = m[1] === '' ? [0] : m[1].split(/[;:]/).map(Number)
    for (let i = 0; i < p.length; i++) {
      const c = p[i]
      if (c === 0) st = { fg: null, bg: null, bold: false, dim: false, italic: false, underline: false, reverse: false }
      else if (c === 1) st.bold = true
      else if (c === 2) st.dim = true
      else if (c === 3) st.italic = true
      else if (c === 4) st.underline = true
      else if (c === 7) st.reverse = true
      else if (c === 22) st.bold = st.dim = false
      else if (c === 23) st.italic = false
      else if (c === 24) st.underline = false
      else if (c === 27) st.reverse = false
      else if (c >= 30 && c <= 37) st.fg = palette16[c - 30]
      else if (c >= 90 && c <= 97) st.fg = palette16[c - 90 + 8]
      else if (c >= 40 && c <= 47) st.bg = palette16[c - 40]
      else if (c >= 100 && c <= 107) st.bg = palette16[c - 100 + 8]
      else if (c === 39) st.fg = null
      else if (c === 49) st.bg = null
      else if (c === 38 || c === 48) {
        let col
        if (p[i + 1] === 5) {
          col = xterm256(p[i + 2])
          i += 2
        } else if (p[i + 1] === 2) {
          col = `rgb(${p[i + 2]},${p[i + 3]},${p[i + 4]})`
          i += 4
        }
        if (c === 38) st.fg = col
        else st.bg = col
      }
    }
    html += '</span>' + span()
  }
  html += esc(text.slice(last)) + '</span>'
  return html
}

async function main() {
  const [inDir, outDir] = process.argv.slice(2)
  const browser = await chromium.launch()
  const page = await browser.newPage({ deviceScaleFactor: 2, viewport: { width: 800, height: 600 } })
  for (const f of fs.readdirSync(inDir).filter((f) => f.endsWith('.ansi')).sort()) {
    const text = fs.readFileSync(path.join(inDir, f), 'utf8').replace(/\n+$/, '')
    const doc = `<!doctype html><meta charset="utf-8"><style>
      body{margin:0;background:#0b0c10;display:inline-block}
      .win{margin:0;border-radius:10px;overflow:hidden;background:${bg0};box-shadow:0 0 0 1px #2a2d37}
      .bar{height:28px;background:#1c1f27;display:flex;align-items:center;gap:8px;padding:0 12px}
      .bar i{width:12px;height:12px;border-radius:50%;display:block}
      pre{margin:0;padding:14px 16px;font:13px/1.35 "DejaVu Sans Mono","JetBrains Mono",Menlo,monospace;color:${fg0};white-space:pre}
    </style><div class="win"><div class="bar"><i style="background:#ff5f57"></i><i style="background:#febc2e"></i><i style="background:#28c840"></i></div><pre>${toHTML(text)}</pre></div>`
    await page.setContent(doc)
    const el = await page.$('.win')
    const out = path.join(outDir, f.replace(/\.ansi$/, '.png'))
    await el.screenshot({ path: out })
    console.log('wrote', out)
  }
  await browser.close()
}

main().catch((e) => {
  console.error(e)
  process.exit(1)
})
