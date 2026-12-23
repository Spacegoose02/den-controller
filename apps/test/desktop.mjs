// Runs the desktop app against a real controller in a real browser, on Linux or Windows:
//   node apps/test/desktop.mjs <controller> <app> <browser> <folder for pictures>
// The passkey itself comes from the browser's own test authenticator.
import { spawn } from 'node:child_process'
import { chmodSync, mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const { chromium } = createRequire(import.meta.url)('playwright-core')
const [den, app, browser, shots] = process.argv.slice(2)
const win = process.platform === 'win32'
const dir = mkdtempSync(join(tmpdir(), 'den-app-'))
const url = 'http://localhost:18420'
mkdirSync(shots, { recursive: true })
const pause = ms => new Promise(f => setTimeout(f, ms))
const fail = m => { throw new Error(m) }
async function until(what, f, ms = 20000) {
  for (const end = Date.now() + ms; Date.now() < end; await pause(250)) {
    const v = await f().catch(() => null)
    if (v) return v
  }
  fail('gave up waiting: ' + what)
}

// The app starts this in place of the browser, which adds a debugging port and a clean profile.
const flags = ['--remote-debugging-port=19222', `--user-data-dir=${join(dir, 'profile')}`, '--no-first-run', '--no-default-browser-check', ...(process.getuid?.() === 0 ? ['--no-sandbox'] : [])]
const wrapper = join(dir, win ? 'browser.cmd' : 'browser')
writeFileSync(wrapper, win
  ? `@"${browser}" ${flags.map(f => `"${f}"`).join(' ')} %*\r\n`
  : `#!/bin/sh\nexec "${browser}" ${flags.map(f => `'${f}'`).join(' ')} "$@"\n`)
if (!win) chmodSync(wrapper, 0o755)
const env = { ...process.env, DEN_APP_BROWSER: wrapper, APPDATA: join(dir, 'config'), XDG_CONFIG_HOME: join(dir, 'config') }
const open = (...args) => new Promise((ok, no) => {
  const p = spawn(app, args, { env, stdio: 'inherit' })
  p.on('error', no)
  p.on('exit', ok)
})

let log = ''
const serve = () => {
  const p = spawn(den, { env: { ...process.env, DEN_HTTP: '1', DEN_URL: url, DEN_LISTEN: '127.0.0.1:18420', DEN_DATA: join(dir, 'data'), DEN_KEYS: join(dir, 'keys') } })
  p.stderr.on('data', d => { log += d })
  return p
}
let server = serve()
let b
try {
  await until('the controller', async () => (await fetch(url + '/healthz')).ok)

  // First start: no address yet, so the app asks for one.
  const first = open()
  b = await until('the browser', () => chromium.connectOverCDP('http://127.0.0.1:19222'))
  const ctx = b.contexts()[0]
  const page = f => until('a window at ' + f, async () => ctx.pages().find(p => p.url().startsWith(f)))
  const ask = await page('http://127.0.0.1:')
  await ask.screenshot({ path: join(shots, 'desktop-address.png') })
  await ask.fill('#address', 'http://den.example.com')
  await ask.click('#go')
  await ask.getByText('use an https address').waitFor()
  await ask.fill('#address', url)
  const closed = ask.waitForEvent('close')
  await ask.click('#go')
  const main = await page(url)
  await closed
  if (await Promise.race([first, pause(15000).then(() => 'still running')]) !== 0) fail('the app kept running after its window closed')
  console.log('ok: asked for the address, opened the controller and closed')

  // An app window has no tabs or address bar.
  const chrome = await main.evaluate(() => ({ bar: outerHeight - innerHeight, standalone: matchMedia('(display-mode: standalone)').matches }))
  console.log('window:', JSON.stringify(chrome))
  if (!chrome.standalone) fail('the controller opened in a tab, not in a window of its own')

  const cdp = await ctx.newCDPSession(main)
  await cdp.send('WebAuthn.enable')
  await cdp.send('WebAuthn.addVirtualAuthenticator', { options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true } })
  await main.getByLabel('Setup code').fill(await until('the setup code', async () => log.match(/setup code: (\S+)/)?.[1]))
  await main.getByLabel('Your name').fill('test')
  await main.getByLabel('Password', { exact: true }).fill('correct horse battery')
  await main.getByLabel('Password again').fill('correct horse battery')
  await main.getByRole('button', { name: 'Create account' }).click()
  await main.getByLabel('Name for this passkey').fill('Desktop app')
  await main.getByRole('button', { name: 'Add a passkey' }).click()
  await main.getByLabel('I saved them somewhere safe').check()
  await main.getByRole('button', { name: 'Continue' }).click()
  await main.getByRole('button', { name: 'Sign out' }).click()
  await main.screenshot({ path: join(shots, 'desktop-sign-in.png') })
  await main.getByRole('button', { name: 'Sign in with a passkey' }).click()
  await main.getByRole('button', { name: 'Sign out' }).waitFor()
  await main.screenshot({ path: join(shots, 'desktop-signed-in.png') })
  console.log('ok: added a passkey and signed in with it')
  await ctx.newPage() // keeps the browser running while the app's windows are closed
  await main.close()

  // Later starts go straight to the controller, still signed in.
  if (await open() !== 0) fail('the second start failed')
  const again = await page(url)
  await again.getByRole('button', { name: 'Sign out' }).waitFor()
  await again.close()
  console.log('ok: the second start went straight there')

  // With the controller gone, the app says so.
  server.kill()
  await until('the controller to stop', () => fetch(url + '/healthz').then(() => false, () => true))
  const third = open()
  const lost = await page('http://127.0.0.1:')
  await lost.getByText("can't be reached").waitFor()
  await lost.screenshot({ path: join(shots, 'desktop-offline.png') })
  server = serve()
  await until('the controller', async () => (await fetch(url + '/healthz')).ok)
  await lost.getByRole('button', { name: 'Try again' }).click()
  await page(url)
  if (await Promise.race([third, pause(15000).then(() => 'still running')]) !== 0) fail('the app kept running after its window closed')
  console.log('ok: explained that the controller was gone, and tried again')
} catch (e) {
  console.log('open pages:', b?.contexts()[0].pages().map(p => p.url()))
  throw e
} finally {
  await b?.newBrowserCDPSession().then(s => s.send('Browser.close')).catch(() => {})
  server.kill()
}
process.exit(0)
