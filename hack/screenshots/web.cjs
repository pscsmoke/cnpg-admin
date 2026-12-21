// Takes the web dashboard screenshots in docs/images/web from a running
// `cnpg-admin serve` against the demo environment. hack/screenshots/run.sh
// starts both; run it rather than this file.
//
//   node hack/screenshots/web.cjs <serve link with ?token=> <output dir>
const { chromium } = require('playwright')

const [link, out = 'docs/images/web'] = process.argv.slice(2)
if (!link) {
  console.error('usage: web.cjs <serve link> [output dir]')
  process.exit(2)
}

const cluster = (ctx, ns, name, tab) => `#/cluster/${ctx}/${ns}/${name}${tab ? '/' + tab : ''}`
const orders = (tab) => cluster('prod-eu', 'orders', 'orders-db', tab)

async function main() {
  const browser = await chromium.launch()
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, colorScheme: 'light' })
  const page = await ctx.newPage()
  await page.goto(link)
  await page.waitForLoadState('networkidle')

  const go = async (hash, wait = 1800) => {
    await page.evaluate((h) => (location.hash = h), hash)
    await page.waitForTimeout(wait)
  }
  const shot = async (name, opts = {}) => {
    await page.waitForTimeout(400)
    await page.screenshot({ path: `${out}/${name}.png`, fullPage: opts.full ?? false, clip: opts.clip })
    console.log('wrote', `${out}/${name}.png`)
  }
  const dialogShot = async (name) => {
    const d = page.getByRole('dialog').last()
    await d.waitFor()
    await page.waitForTimeout(600)
    await d.screenshot({ path: `${out}/${name}.png` })
    console.log('wrote', `${out}/${name}.png`)
  }
  const click = (name) => page.getByRole('button', { name, exact: false }).first().click()
  const closeDialogs = async () => {
    for (let i = 0; i < 3; i++) {
      if ((await page.getByRole('dialog').count()) === 0) return
      await page.keyboard.press('Escape')
      await page.waitForTimeout(300)
    }
  }

  // Fleet, light and dark, and the command palette.
  await go('#/', 3000)
  await shot('fleet', { full: true })
  await page.evaluate(() => document.documentElement.classList.add('dark'))
  await shot('fleet-dark', { full: true })
  await page.evaluate(() => document.documentElement.classList.remove('dark'))
  await page.keyboard.press('Control+k')
  await page.waitForTimeout(500)
  await page.keyboard.type('orders')
  await shot('command-palette')
  await page.keyboard.press('Escape')

  // A cluster and its tabs.
  await go(orders(), 2500)
  await shot('cluster-overview', { full: true })
  await go(orders('metrics'), 3500)
  await shot('cluster-metrics', { full: true })
  for (const tab of ['backups', 'databases', 'roles', 'poolers', 'config', 'upgrade', 'restore']) {
    await go(orders(tab), 2200)
    await shot(`cluster-${tab}`, { full: true })
  }
  await go(orders('logs'), 3000)
  await shot('cluster-logs')
  await go(orders('audit'), 3000)
  await shot('cluster-query-audit', { full: true })

  // A degraded cluster.
  await go(cluster('prod-eu', 'payments', 'payments-db'), 2500)
  await shot('cluster-degraded', { full: true })

  // Plans: what a change looks like before it is applied.
  await go(orders(), 2000)
  await click('Switch over')
  await page.getByRole('button', { name: 'Check plan' }).click()
  await dialogShot('plan-switchover')
  await closeDialogs()

  await go(orders('config'), 2500)
  const workMem = page.locator('input[value="8MB"]').first()
  if (await workMem.count()) {
    await workMem.fill('16MB')
  }
  await page.getByRole('button', { name: /Check/ }).last().click()
  await dialogShot('plan-config')
  await closeDialogs()

  await go(orders('databases'), 2200)
  const drop = page.getByRole('button', { name: /^Drop/ }).first()
  if (await drop.count()) {
    await drop.click()
    await page.getByRole('button', { name: /Check/ }).last().click()
    await dialogShot('plan-drop-database')
    await closeDialogs()
  }

  // Apply one change from the web so the audit log has a web record.
  await go(orders(), 2000)
  await click('Back up now')
  await page.getByRole('button', { name: 'Check plan' }).click()
  await page.getByRole('dialog').last().getByRole('button', { name: 'Apply' }).click()
  await page.waitForTimeout(1500)
  await closeDialogs()

  // New cluster wizard.
  await go('#/new/prod-eu', 2500)
  await shot('create-cluster', { full: true })

  // Admin audit log.
  await go('#/audit', 3000)
  await page.locator('select').last().selectOption('prod-eu')
  await page.waitForTimeout(1500)
  await shot('audit-log', { full: true })

  // Team mode, by answering /api/session as a team-mode server would: the
  // sign-in page, then signed in as a person from the identity provider.
  const team = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 })
  await team.addCookies(await ctx.cookies())
  const tp = await team.newPage()
  await tp.route('**/api/session', (route) =>
    route.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ error: 'sign in first', code: 'login' }) }),
  )
  await tp.goto(link.replace(/\?.*$/, ''))
  await tp.waitForTimeout(1500)
  await tp.screenshot({ path: `${out}/team-sign-in.png` })
  console.log('wrote', `${out}/team-sign-in.png`)
  await tp.unroute('**/api/session')
  await tp.route('**/api/session', async (route) => {
    const res = await route.fetch()
    const body = await res.json()
    body.mode = 'team'
    body.identity = { user: 'oidc:alice@example.com', groups: ['oidc:dba', 'system:authenticated'], email: 'alice@example.com', name: 'Alice Doe', source: 'oidc' }
    await route.fulfill({ response: res, json: body })
  })
  await tp.reload()
  await tp.waitForTimeout(3000)
  await tp.screenshot({ path: `${out}/team-signed-in.png` })
  console.log('wrote', `${out}/team-signed-in.png`)
  await team.close()

  // Phone width.
  await page.setViewportSize({ width: 390, height: 844 })
  await go('#/', 2500)
  await shot('fleet-mobile')

  await browser.close()
}

main().catch((e) => {
  console.error(e)
  process.exit(1)
})
