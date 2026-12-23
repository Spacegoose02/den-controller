// Runs the Android app against a real controller on an emulator that allows "adb root":
//   node apps/test/android.mjs <controller> <apk> <folder for pictures>
// Chrome on Android has no test authenticator, and an emulator has no Google account to keep a passkey
// in. So this checks that Android takes over when one is asked for, and signs in with a password and codes.
import { execFileSync, spawn } from 'node:child_process'
import { createHmac } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const { chromium } = createRequire(import.meta.url)('playwright-core')
const [den, apk, shots] = process.argv.slice(2)
const pkg = 'io.github.spacegoose02.den'
const dir = mkdtempSync(join(tmpdir(), 'den-android-'))
const url = 'https://localhost:8430'
mkdirSync(shots, { recursive: true })
const pause = ms => new Promise(f => setTimeout(f, ms))
const run = (cmd, ...args) => execFileSync(cmd, args, { encoding: 'utf8', cwd: dir, maxBuffer: 64 << 20 })
const adb = (...args) => run('adb', ...args)
const sh = cmd => adb('shell', cmd)
const picture = name => writeFileSync(join(shots, name), execFileSync('adb', ['exec-out', 'screencap', '-p'], { maxBuffer: 64 << 20 }))
async function until(what, f, ms = 60000) {
  for (const end = Date.now() + ms; Date.now() < end; await pause(500)) {
    let v
    try { v = await f() } catch { v = null }
    if (v) return v
  }
  throw new Error('gave up waiting: ' + what)
}

/** What is on the screen, as the accessibility service sees it. */
const screen = () => {
  sh('uiautomator dump /sdcard/ui.xml')
  return sh('cat /sdcard/ui.xml')
}
const words = () => [...screen().matchAll(/(?:text|content-desc)="([^"]+)"/g)].map(m => m[1]).join(' | ')
/** The six digits an authenticator app would show now. */
function totp(secret) {
  const bits = [...secret].map(c => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0')).join('')
  const step = Buffer.alloc(8)
  step.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)))
  const h = createHmac('sha1', Buffer.from(bits.match(/.{8}/g).map(b => parseInt(b, 2)))).update(step).digest()
  return String((h.readUInt32BE(h[19] & 15) & 0x7fffffff) % 1e6).padStart(6, '0')
}
async function tap(id) {
  const [, a, b, c, d] = await until('the ' + id + ' button', () => screen().match(new RegExp(`resource-id="${pkg}:id/${id}"[^>]*bounds="\\[(\\d+),(\\d+)\\]\\[(\\d+),(\\d+)\\]"`)))
  sh(`input tap ${(+a + +c) / 2 | 0} ${(+b + +d) / 2 | 0}`)
}
async function tapWords(text) {
  const [, a, b, c, d] = await until('"' + text + '" on the screen', () => screen().match(new RegExp(`text="${text}"[^>]*bounds="\\[(\\d+),(\\d+)\\]\\[(\\d+),(\\d+)\\]"`)))
  sh(`input tap ${(+a + +c) / 2 | 0} ${(+b + +d) / 2 | 0}`)
}
async function type(text) {
  await tap('address')
  sh('input keyevent KEYCODE_MOVE_END')
  sh('input keyevent ' + Array(60).fill('KEYCODE_DEL').join(' '))
  sh('input text ' + text)
  sh('input keyevent KEYCODE_ESCAPE')
}

// A certificate authority of our own, installed the way an owner installs one.
writeFileSync(join(dir, 'ext'), 'subjectAltName=DNS:localhost\nextendedKeyUsage=serverAuth\n')
run('openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'ca.key', '-out', 'ca.crt', '-days', '30', '-subj', '/CN=Home test CA', '-addext', 'basicConstraints=critical,CA:TRUE')
run('openssl', 'req', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'den.key', '-out', 'den.csr', '-subj', '/CN=localhost')
run('openssl', 'x509', '-req', '-in', 'den.csr', '-CA', 'ca.crt', '-CAkey', 'ca.key', '-CAcreateserial', '-out', 'den.crt', '-days', '30', '-extfile', 'ext')

let log = ''
const server = spawn(den, { env: { ...process.env, DEN_URL: url, DEN_LISTEN: '127.0.0.1:8430', DEN_DATA: join(dir, 'data'), DEN_KEYS: join(dir, 'keys'), DEN_TLS_CERT: join(dir, 'den.crt'), DEN_TLS_KEY: join(dir, 'den.key') } })
server.stderr.on('data', d => { log += d })

let b
try {
  // Right after it starts, the emulator still drops connections, and switching to root drops one too.
  await until('root on the emulator', async () => {
    if (sh('id -u').trim() === '0') return true
    adb('root')
    await pause(2000)
  })
  adb('reverse', 'tcp:8430', 'tcp:8430')
  sh('settings put secure show_ime_with_hard_keyboard 0')
  sh(`echo "chrome --no-first-run --disable-fre --no-default-browser-check" > /data/local/tmp/chrome-command-line; chmod 644 /data/local/tmp/chrome-command-line`)
  sh('am set-debug-app --persistent com.android.chrome')
  console.log('Chrome', sh('dumpsys package com.android.chrome').match(/versionName=(\S+)/)?.[1], 'on Android', sh('getprop ro.build.version.release').trim())
  adb('install', '-r', apk)
  adb('logcat', '-c')

  // Before the phone trusts the certificate, the app says so.
  const start = () => sh(`am start -W -n ${pkg}/.MainActivity`)
  start()
  await until('the address page', () => screen().includes(`${pkg}:id/address`))
  picture('android-address.png')
  await type('http://localhost:8430')
  await tap('connect')
  await until('a warning about http', () => screen().includes('an https address'))
  await type('localhost:8430')
  await tap('connect')
  await until('a warning about the certificate', () => screen().includes('trust the certificate'))
  picture('android-certificate.png')
  console.log('ok: refused http and an untrusted certificate')

  const hash = run('openssl', 'x509', '-in', 'ca.crt', '-noout', '-subject_hash_old').trim()
  const store = '/data/misc/user/0/cacerts-added'
  sh(`mkdir -p ${store}`)
  adb('push', join(dir, 'ca.crt'), `${store}/${hash}.0`)
  sh(`chown -R system:system ${store}; chmod 755 ${store}; chmod 644 ${store}/${hash}.0; restorecon -R ${store}`)
  sh(`am force-stop ${pkg}; am force-stop com.android.chrome`)

  start()
  await type('localhost:8430')
  await tap('connect')
  await until('Chrome in front', () => /ResumedActivity.*com\.android\.chrome/.test(sh('dumpsys activity activities')))
  adb('forward', 'tcp:19223', 'localabstract:chrome_devtools_remote')
  b = await until('Chrome\'s debugging port', () => chromium.connectOverCDP('http://127.0.0.1:19223'))
  const ctx = b.contexts()[0]
  const main = await until('the controller', () => ctx.pages().find(p => p.url().startsWith(url)))
  await main.getByLabel('Setup code').waitFor()

  // Chrome drops its address bar only after the controller vouched for the app.
  await until('the address bar to go away', () => {
    const s = screen()
    return s.includes('com.android.chrome') && !/com\.android\.chrome:id\/(url_bar|toolbar|location_bar)"/.test(s)
  }).catch(e => { picture('android-failed.png'); throw e })
  console.log('ok: opened the controller full screen, without an address bar')

  // Playwright misses its target while Android's keyboard is open, so the page presses its own buttons.
  const press = l => l.evaluate(e => e.click())
  await main.getByLabel('Setup code').fill(await until('the setup code', () => log.match(/setup code: (\S+)/)?.[1]))
  await main.getByLabel('Your name').fill('test')
  await main.getByLabel('Password', { exact: true }).fill('correct horse battery')
  await main.getByLabel('Password again').fill('correct horse battery')
  await press(main.getByRole('button', { name: 'Create account' }))
  await main.getByRole('button', { name: 'Add a passkey' }).waitFor()
  if (!await main.evaluate(() => isSecureContext && 'PublicKeyCredential' in window)) throw new Error('no passkeys here')
  sh('locksettings set-pin 1234')
  await tapWords('Add a passkey')
  await until('Android to ask about the passkey', () => /mCurrentFocus.*credentialmanager/i.test(sh('dumpsys window')))
  await pause(1500)
  picture('android-passkey.png')
  console.log('ok: Android offered to make a passkey')
  sh('input keyevent KEYCODE_BACK')
  await pause(1500)
  sh('locksettings clear --old 1234')
  await main.reload()

  await press(main.getByRole('button', { name: 'Set up an authenticator app' }))
  const secret = (await main.locator('form code').innerText()).replace(/\s/g, '')
  await main.getByLabel('6-digit code').fill(totp(secret))
  await press(main.getByRole('button', { name: 'Turn on' }))
  const recovery = await main.locator('.codes li').first().innerText()
  await press(main.getByLabel('I saved them somewhere safe'))
  await press(main.getByRole('button', { name: 'Continue' }))
  await press(main.getByRole('link', { name: 'More' }))
  await press(main.getByRole('button', { name: 'Sign out' }))
  await main.getByLabel('Name', { exact: true }).fill('test')
  picture('android-sign-in.png')
  await main.getByLabel('Password', { exact: true }).fill('correct horse battery')
  await main.getByLabel('Authenticator or recovery code').fill(recovery)
  await press(main.getByRole('button', { name: 'Sign in', exact: true }))
  await main.getByRole('link', { name: 'Systems' }).waitFor()
  await pause(1000)
  picture('android-signed-in.png')
  console.log('ok: signed in')

  // Chrome asks about notifications itself, and Android may then ask about Chrome.
  await main.evaluate(async () => {
    await navigator.serviceWorker.register('/sw.js')
    await navigator.serviceWorker.ready
    void Notification.requestPermission().then(p => { document.documentElement.dataset.allowed = p })
  })
  await until('Chrome to ask about notifications', () => screen().includes('wants to send you notifications'))
  picture('android-notification-question.png')
  const allowed = await until('the answer to reach the page', async () => {
    if (screen().includes('text="Allow"')) {
      await tapWords('Allow')
      await pause(1500)
    }
    return main.evaluate(() => document.documentElement.dataset.allowed)
  })
  if (allowed !== 'granted') throw new Error('notifications are ' + allowed + ', although the owner allowed them')
  await main.evaluate(async () => (await navigator.serviceWorker.ready).showNotification('Test alert'))
  await until('the notification', () => sh('dumpsys notification --noredact').split('NotificationRecord(').some(n => n.includes('pkg=com.android.chrome') && n.includes('Test alert')))
  sh('cmd statusbar expand-notifications')
  await pause(1500)
  picture('android-notification.png')
  sh('cmd statusbar collapse')
  console.log('ok: showed a notification')

  // Later starts go straight there, still signed in.
  sh('input keyevent KEYCODE_HOME')
  sh(`am force-stop ${pkg}`)
  start()
  await until('Chrome in front again', () => /ResumedActivity.*com\.android\.chrome/.test(sh('dumpsys activity activities')))
  if (screen().includes(`${pkg}:id/address`)) throw new Error('asked for the address again')
  console.log('ok: the second start went straight there')
} catch (e) {
  try { picture('android-failed.png') } catch { /* the emulator may be gone */ }
  const all = adb('logcat', '-d')
  writeFileSync(join(shots, 'logcat.txt'), all)
  console.log('in front:', sh('dumpsys activity activities | grep -m3 ResumedActivity; dumpsys window | grep mCurrentFocus'))
  try { console.log('on screen:', words()) } catch { /* nothing to read */ }
  console.log(all.split('\n').filter(l => /AndroidRuntime|TWALauncher|TwaLauncher|OriginVerif|AssetLink|spacegoose02|CertPath|cr_(CustomTab|Trusted)/.test(l)).slice(-60).join('\n'))
  writeFileSync(join(shots, 'controller.txt'), log.replace(/setup code: \S+/, 'setup code: (hidden)'))
  throw e
} finally {
  server.kill()
}
process.exit(0)
