import { useState, type ReactNode } from 'react'
import { api, createPasskey, usePasskey, type Status } from './api'
import { Button, Card, Field, Note, useAction } from './ui'

const Frame = ({ title, children }: { title: string; children: ReactNode }) => (
  <><div id="strip" /><main className="entry">
    <div className="disp brand big"><img src="/icons/icon-192.png" alt="" width="44" height="44" />Den Controller</div>
    <Card title={title}>{children}</Card>
  </main></>
)

const Insecure = () => isSecureContext ? null : (
  <Note tone="warn">This connection isn't encrypted, so others on your network could read your password. Open the controller over https.</Note>
)

export function Setup({ done }: { done: () => void }) {
  const [code, setCode] = useState('')
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [again, setAgain] = useState('')
  const { busy, error, form } = useAction()
  return (
    <Frame title="Set up your account">
      <Insecure />
      <form onSubmit={form(async () => {
        if (password !== again) throw new Error("The two passwords don't match.")
        await api('POST', '/setup', { code, name, password })
        done()
      })}>
        <Field label="Setup code" help="Printed in the container's log at first start" value={code} onChange={e => setCode(e.target.value)} autoCapitalize="none" autoComplete="off" spellCheck={false} required />
        <Field label="Your name" value={name} onChange={e => setName(e.target.value)} autoComplete="username" maxLength={64} required />
        <Field label="Password" help="At least 12 characters. A few random words work well." type="password" value={password} onChange={e => setPassword(e.target.value)} autoComplete="new-password" minLength={12} required />
        <Field label="Password again" type="password" value={again} onChange={e => setAgain(e.target.value)} autoComplete="new-password" required />
        {error && <Note tone="bad">{error}</Note>}
        <Button type="submit" look="main" disabled={busy}>Create account</Button>
      </form>
    </Frame>
  )
}

export function Login({ st, done }: { st: Status; done: () => void }) {
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [open, setOpen] = useState(!st.passkeyLogin)
  const { busy, error, run, form } = useAction()
  return (
    <Frame title="Sign in">
      <Insecure />
      {st.passkeyLogin && <Button look="main" icon="key" disabled={busy} onClick={() => run(async () => { await usePasskey('/login'); done() })}>Sign in with a passkey</Button>}
      {!open && error && <Note tone="bad">{error}</Note>}
      {!open && <Button onClick={() => setOpen(true)}>Use your password</Button>}
      {open && (
        <form onSubmit={form(async () => { await api('POST', '/login', { name, password, code }); done() })}>
          <Field label="Name" value={name} onChange={e => setName(e.target.value)} autoComplete="username" required />
          <Field label="Password" type="password" value={password} onChange={e => setPassword(e.target.value)} autoComplete="current-password" required />
          <Field label="Authenticator or recovery code" help="Leave this empty only if you haven't added a second step yet" value={code} onChange={e => setCode(e.target.value)} autoComplete="one-time-code" />
          {error && <Note tone="bad">{error}</Note>}
          <Button type="submit" look={st.passkeyLogin ? undefined : 'main'} disabled={busy}>Sign in</Button>
        </form>
      )}
    </Frame>
  )
}

export function AddTotp({ done }: { done: (codes: string[] | null) => void }) {
  const [t, setT] = useState<{ secret: string; qr: string }>()
  const [code, setCode] = useState('')
  const { busy, error, run, form } = useAction()
  if (!t) {
    return <>
      <Button disabled={busy} onClick={() => run(async () => setT(await api('POST', '/account/totp/begin')))}>Set up an authenticator app</Button>
      {error && <Note tone="bad">{error}</Note>}
    </>
  }
  return (
    <form onSubmit={form(async () => done((await api<{ recovery: string[] | null }>('POST', '/account/totp', { secret: t.secret, code })).recovery))}>
      <p>Scan this with your authenticator app, then type the 6 digits it shows.</p>
      <img className="qr" src={t.qr} alt="QR code for your authenticator app" />
      <p className="m">Can't scan? Type this key: <code>{t.secret.match(/.{4}/g)!.join(' ')}</code></p>
      <Field label="6-digit code" inputMode="numeric" autoComplete="one-time-code" value={code} onChange={e => setCode(e.target.value)} required />
      {error && <Note tone="bad">{error}</Note>}
      <Button type="submit" look="main" disabled={busy}>Turn on</Button>
    </form>
  )
}

export function AddPasskey({ done, main }: { done: (codes: string[] | null) => void; main?: boolean }) {
  const [name, setName] = useState('')
  const { busy, error, form } = useAction()
  return (
    <form onSubmit={form(async () => { const r = await createPasskey(name); setName(''); done(r.recovery) })}>
      <Field label="Name for this passkey" placeholder="Pixel phone" value={name} onChange={e => setName(e.target.value)} maxLength={64} />
      {error && <Note tone="bad">{error}</Note>}
      <Button type="submit" icon="key" look={main ? 'main' : undefined} disabled={busy}>Add a passkey</Button>
    </form>
  )
}

export const passkeyHelp = (st: Status) => st.passkeySetup
  ? "Passkeys work only at the controller's own web address. Open it there to use one."
  : 'Passkeys need a domain name and https. Set DEN_URL to turn them on.'

export function AddFactor({ st, done }: { st: Status; done: (codes: string[] | null) => void }) {
  return (
    <Frame title="Add a second step">
      <p>A password alone isn't enough to protect every server you own, so nothing else opens until you add one of these.</p>
      {st.passkeys ? <><AddPasskey done={done} main /><p className="m">Or:</p></> : <Note>{passkeyHelp(st)}</Note>}
      <AddTotp done={done} />
    </Frame>
  )
}

export function RecoveryCodes({ codes, done }: { codes: string[]; done: () => void }) {
  const [saved, setSaved] = useState(false)
  return (
    <Frame title="Save your recovery codes">
      <p>If you lose your phone, one of these gets you in, together with your password. Each works once. They won't be shown again, so print them or put them in a password manager.</p>
      <ul className="codes">{codes.map(c => <li key={c}>{c}</li>)}</ul>
      <label className="check"><input type="checkbox" checked={saved} onChange={e => setSaved(e.target.checked)} />I saved them somewhere safe</label>
      <Button look="main" disabled={!saved} onClick={done}>Continue</Button>
    </Frame>
  )
}
