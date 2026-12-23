import { useCallback, useEffect, useRef, useState } from 'react'
import { api, hooks, usePasskey, type Status } from './api'
import { AddFactor, Login, RecoveryCodes, Setup } from './Entry'
import { Systems } from './Systems'
import { Activity, Settings, Themes } from './Settings'
import { Updates } from './Updates'
import { PassphraseForm } from './Vault'
import { Button, Dialog, Field, Icon, Note, useAction, type IconName } from './ui'

const pages: [string, string, IconName][] = [
  ['', 'Systems', 'server'],
  ['updates', 'Updates', 'up'],
  ['activity', 'Activity', 'log'],
  ['themes', 'Themes', 'brush'],
  ['settings', 'Settings', 'gear'],
]

const here = () => location.hash.replace(/^#\/?/, '').split('/')

export function App() {
  const [st, setSt] = useState<Status>()
  const [codes, setCodes] = useState<string[] | null>(null)
  const [route, setRoute] = useState(here)
  const [ask, setAsk] = useState(false)
  const answer = useRef<((ok: boolean) => void) | undefined>(undefined)
  const [vault, setVault] = useState<{ first: boolean; done: (ok: boolean) => void }>()
  const { error, run } = useAction()

  const load = useCallback(() => run(async () => setSt(await api<Status>('GET', '/status'))), []) // eslint-disable-line
  useEffect(() => {
    void load()
    hooks.signedOut(() => setSt(s => (s?.signedIn ? { ...s, signedIn: false } : s)))
    hooks.confirm(() => new Promise(ok => { answer.current?.(false); answer.current = ok; setAsk(true) }))
    hooks.vault(first => new Promise(ok => setVault({ first, done: x => { setVault(undefined); ok(x) } })))
    const f = () => { setRoute(here()); scrollTo(0, 0) }
    addEventListener('hashchange', f)
    return () => removeEventListener('hashchange', f)
  }, [load])

  const settle = (ok: boolean) => { setAsk(false); answer.current?.(ok); answer.current = undefined }

  if (!st) {
    return <main className="entry">{error ? <><Note tone="bad">{error}</Note><Button onClick={load}>Try again</Button></> : <p>Loading…</p>}</main>
  }
  if (st.needsSetup) return <Setup done={load} />
  if (!st.signedIn) return <Login st={st} done={load} />
  if (codes) return <RecoveryCodes codes={codes} done={() => { setCodes(null); void load() }} />
  if (st.needsFactor) return <AddFactor st={st} done={c => { if (c) setCodes(c); else void load() }} />

  const page = pages.some(p => p[0] === route[0]) ? route[0] : ''
  return (
    <>
      <div id="strip" />
      <header id="top">
        <a href="#/" className="disp brand"><img src="/icons/icon.svg" alt="" width="28" height="28" />Den Controller</a>
        <nav aria-label="Main">
          {pages.map(([id, name, icon]) => (
            <a key={id} href={'#/' + id} aria-current={page === id ? 'page' : undefined}><Icon name={icon} /><span>{name}</span></a>
          ))}
        </nav>
        <Button look="quiet" icon="out" onClick={() => run(async () => { await api('POST', '/logout'); await load() })}>Sign out</Button>
      </header>
      <main>
        {!isSecureContext && <Note tone="warn">This connection isn't encrypted, so others on your network could read what you type. Open the controller over https.</Note>}
        {error && <Note tone="bad">{error}</Note>}
        {page === '' && <Systems path={route} />}
        {page === 'updates' && <Updates />}
        {page === 'activity' && <Activity />}
        {page === 'themes' && <Themes />}
        {page === 'settings' && <Settings st={st} showCodes={setCodes} />}
      </main>
      {vault && <VaultDialog {...vault} />}
      {ask && <Confirm passkeys={st.passkeyLogin} done={settle} />}
    </>
  )
}

function VaultDialog({ first, done }: { first: boolean; done: (ok: boolean) => void }) {
  return (
    <Dialog title={first ? 'Protect your controls' : 'Unlock your controls'} onClose={() => done(false)}>
      <p>{first
        ? "Everything that can change a system is locked with a passphrase that only you know. Choose it now, and keep it in your password manager."
        : 'Enter your vault passphrase. Controls then stay open for 15 minutes.'}</p>
      <PassphraseForm first={first} done={() => done(true)} cancel={() => done(false)} />
    </Dialog>
  )
}

function Confirm({ passkeys, done }: { passkeys: boolean; done: (ok: boolean) => void }) {
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const { busy, error, run, form } = useAction()
  return (
    <Dialog title="Confirm that it's you" onClose={() => done(false)}>
      <p>This changes something important. You won't be asked again for 5 minutes.</p>
      {passkeys && <Button look="main" icon="key" disabled={busy} onClick={() => run(async () => { await usePasskey('/confirm'); done(true) })}>Use your passkey</Button>}
      <form onSubmit={form(async () => { await api('POST', '/confirm', { password, code }); done(true) })}>
        {passkeys && <p className="m">Or use your password:</p>}
        <Field label="Password" type="password" autoComplete="current-password" value={password} onChange={e => setPassword(e.target.value)} required />
        <Field label="Authenticator or recovery code" autoComplete="one-time-code" value={code} onChange={e => setCode(e.target.value)} required />
        {error && <Note tone="bad">{error}</Note>}
        <div className="row"><Button type="submit" look={passkeys ? undefined : 'main'} disabled={busy}>Confirm</Button><Button onClick={() => done(false)}>Cancel</Button></div>
      </form>
    </Dialog>
  )
}
