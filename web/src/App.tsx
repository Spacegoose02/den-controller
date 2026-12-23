import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { api, hooks, usePasskey, type Status, type System } from './api'
import { pages as extra, type Page } from './extend'
import { AddFactor, Login, RecoveryCodes, Setup } from './Entry'
import { useLoad, type Alerts } from './health'
import { Systems } from './Systems'
import { Activity, Settings, Themes } from './Settings'
import { PassphraseForm } from './Vault'
import { Button, Card, Dialog, Field, Icon, Note, useAction } from './ui'

const pages = [
  ...extra,
  { id: '', name: 'Systems', icon: 'server', order: 0, Component: Systems },
  { id: 'activity', name: 'Activity', icon: { path: 'M12 3a9 9 0 100 18 9 9 0 000-18M12 7v5l3 2' }, order: 80, Component: Activity },
  { id: 'themes', name: 'Themes', icon: 'brush', order: 90, Component: Themes },
  // Settings needs more than a path, so it is drawn below.
  { id: 'settings', name: 'Settings', icon: 'gear', order: 100, Component: () => null },
].sort((a, b) => a.order - b.order) as Page[]
/** The pages in a phone's menu, besides More. */
const onPhone = ['', 'health', 'updates', 'connect']
/** The side menu leaves a gap between looking, managing and setting up. */
const group = (p: Page) => (p.order < 30 ? 0 : p.order < 90 ? 1 : 2)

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

  const more = route[0] === 'more'
  const page = pages.find(p => p.id === route[0]) ?? pages[0]
  const signOut = (look?: 'quiet') => <Button look={look} icon="out" onClick={() => run(async () => { await api('POST', '/logout'); await load() })}>Sign out</Button>
  return (
    <>
      <div id="strip" />
      <div id="frame">
        <Menu page={more ? undefined : page} more={more} foot={signOut('quiet')} />
        <main>
          {!isSecureContext && <Note tone="warn">This connection isn't encrypted, so others on your network could read what you type. Open the controller over https.</Note>}
          {error && <Note tone="bad">{error}</Note>}
          {more ? <><div className="head"><h1>More</h1></div><Card title="Pages"><nav className="list" aria-label="More pages">{pages.filter(p => !onPhone.includes(p.id)).map(p => <a key={p.id} href={'#/' + p.id}><Icon name={p.icon} /><span>{p.name}</span></a>)}</nav></Card><div>{signOut()}</div></>
            : page.id === 'settings' ? <Settings st={st} showCodes={setCodes} />
              : <page.Component key={page.id} path={route} />}
        </main>
      </div>
      {vault && <VaultDialog {...vault} />}
      {ask && <Confirm passkeys={st.passkeyLogin} done={settle} />}
    </>
  )
}

/** Down the side on a desktop, and along the bottom on a phone. */
function Menu({ page, more, foot }: { page?: Page; more: boolean; foot: ReactNode }) {
  const alerts = useLoad<Alerts>('/health/alerts', 60).data?.open.length
  const updates = useLoad<System[]>('/systems', 60).data?.reduce((n, s) => n + s.updates, 0)
  const count = (p: Page) => (p.id === 'health' ? [alerts, 'open'] : p.id === 'updates' ? [updates, 'waiting'] : []) as [number?, string?]
  return (
    <header id="menu">
      <a href="#/" className="disp brand"><img src="/icons/icon-192.png" alt="" width="30" height="30" /><span>Den Controller</span></a>
      <nav aria-label="Main">
        {pages.map((p, i) => {
          const [n, word] = count(p)
          return (
            <a key={p.id} href={'#/' + p.id} className={[onPhone.includes(p.id) ? '' : 'hide', i && group(p) !== group(pages[i - 1]) ? 'gap' : ''].join(' ').trim() || undefined} aria-current={page === p ? 'page' : undefined}>
              <Icon name={p.icon} /><span>{p.name}</span>{!!n && <span className="num count">{n}<span className="said"> {word}</span></span>}
            </a>
          )
        })}
        <a href="#/more" className="only-phone" aria-current={more || (page && !onPhone.includes(page.id)) ? 'page' : undefined}><Icon name="more" /><span>More</span></a>
      </nav>
      <div className="foot">{foot}</div>
    </header>
  )
}

function VaultDialog({ first, done }: { first: boolean; done: (ok: boolean) => void }) {
  return (
    <Dialog title={first ? 'Protect your vault' : 'Unlock your vault'} onClose={() => done(false)}>
      <p>{first
        ? "Everything that can change a system is locked with a passphrase that only you know. Choose it now, and keep it in your password manager."
        : 'Enter your vault passphrase. The vault then stays open for a day, or until you close the browser.'}</p>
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
      <p>This changes something important, so show that it's you first.</p>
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
