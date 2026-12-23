import { useCallback, useEffect, useState } from 'react'
import { api, type Account, type AuditEntry, type Status } from './api'
import { AddPasskey, AddTotp, passkeyHelp } from './Entry'
import { chooseEffects, chooseTheme, currentTheme, effectsOn, themes } from './theme'
import { ago, Button, Card, Field, Note, Tag, useAction, when } from './ui'

const device = (a: string) => {
  const os = /Android/.test(a) ? 'Android' : /Windows/.test(a) ? 'Windows' : /iPhone|iPad/.test(a) ? 'iPhone or iPad' : /Mac OS/.test(a) ? 'Mac' : /Linux/.test(a) ? 'Linux' : 'Unknown device'
  const b = /Edg\//.test(a) ? 'Edge' : /Firefox\//.test(a) ? 'Firefox' : /Chrome\//.test(a) ? 'Chrome' : /Safari\//.test(a) ? 'Safari' : ''
  return b ? `${b} on ${os}` : os
}

export function Settings({ st, showCodes }: { st: Status; showCodes: (c: string[]) => void }) {
  const [me, setMe] = useState<Account>()
  const [password, setPassword] = useState('')
  const [adding, setAdding] = useState(false)
  const [saved, setSaved] = useState('')
  const { busy, error, run, form } = useAction()
  const load = useCallback(async () => setMe(await api<Account>('GET', '/account')), [])
  useEffect(() => { void run(load) }, [load]) // eslint-disable-line
  const act = (method: string, path: string) => run(async () => { await api(method, path); await load() })
  const added = (c: string[] | null) => { setAdding(false); if (c) showCodes(c); else void run(load) }
  if (!me) return error ? <Note tone="bad">{error}</Note> : <p className="onbg">Loading…</p>
  return (
    <>
      <div className="head"><div><h1>Settings</h1><p>Signed in as {me.name}. Version {st.version?.slice(0, 7)}.</p></div></div>
      {error && <Note tone="bad">{error}</Note>}
      <div className="grid two">
        <Card title="Passkeys">
          {me.passkeys.length > 0 && <ul className="list">{me.passkeys.map(p => (
            <li key={p.id}><div><b>{p.name}</b><div className="m">{p.usedAt ? 'Last used ' + ago(p.usedAt) : 'Not used yet'}</div></div>
              <Button look="danger" disabled={busy} onClick={() => act('DELETE', '/account/passkeys/' + p.id)}>Remove</Button></li>
          ))}</ul>}
          {st.passkeys ? <AddPasskey done={added} /> : <Note>{passkeyHelp(st)}</Note>}
        </Card>
        <Card title="Authenticator app" side={me.totp ? <Tag tone="ok">On</Tag> : 'Off'}>
          {me.totp && !adding && <div className="row"><Button onClick={() => setAdding(true)}>Move to a new phone</Button><Button look="danger" disabled={busy} onClick={() => act('DELETE', '/account/totp')}>Remove</Button></div>}
          {(!me.totp || adding) && <AddTotp done={added} />}
          <hr />
          <p>{me.recoveryLeft} recovery codes left.</p>
          <Button disabled={busy} onClick={() => run(async () => showCodes((await api<{ recovery: string[] }>('POST', '/account/recovery')).recovery))}>Make new codes</Button>
          <p className="m">New codes replace the old ones.</p>
        </Card>
        <Vault />
        <Card title="Password">
          <form onSubmit={form(async () => { setSaved(''); await api('POST', '/account/password', { password }); setPassword(''); setSaved('Password changed. Your other devices were signed out.'); await load() })}>
            <Field label="New password" help="At least 12 characters" type="password" autoComplete="new-password" minLength={12} value={password} onChange={e => setPassword(e.target.value)} required />
            {saved && <Note tone="ok">{saved}</Note>}
            <Button type="submit" disabled={busy}>Change password</Button>
          </form>
        </Card>
      </div>
      <Card title="Signed-in devices">
        <ul className="list">{me.sessions.map(s => (
          <li key={s.id}><div><b>{device(s.agent)}</b><div className="m">{s.ip}, active {ago(s.seenAt)}</div></div>
            {s.current ? <Tag tone="ok">This device</Tag> : <Button disabled={busy} onClick={() => act('DELETE', '/account/sessions/' + s.id)}>Sign out</Button>}</li>
        ))}</ul>
        <p className="m">Devices are signed out after 30 minutes without use, and after 12 hours in any case.</p>
      </Card>
    </>
  )
}

function Vault() {
  const [v, setV] = useState<{ hasPassphrase: boolean; unlocked: boolean; until?: number }>()
  const [pass, setPass] = useState('')
  const [again, setAgain] = useState('')
  const { busy, error, run, form } = useAction()
  const load = async () => setV(await api('GET', '/vault'))
  useEffect(() => { void run(load) }, []) // eslint-disable-line
  const send = (path: string, body?: unknown) => async () => { await api('POST', '/vault/' + path, body); setPass(''); setAgain(''); await load() }
  if (!v) return <Card title="Credential vault">{error ? <Note tone="bad">{error}</Note> : 'Loading…'}</Card>
  return (
    <Card title="Credential vault" side={v.hasPassphrase ? <Tag tone={v.unlocked ? 'warn' : 'ok'}>{v.unlocked ? 'Unlocked' : 'Locked'}</Tag> : 'Not set up'}>
      <p>Read-only credentials are always available, so monitoring works while you're away. Anything that can change a system will need this passphrase.</p>
      {!v.hasPassphrase && (
        <form onSubmit={form(async () => { if (pass !== again) throw new Error("The two passphrases don't match."); await send('passphrase', { old: '', new: pass })() })}>
          <p className="m">You don't need it yet: nothing in this version can change a system.</p>
          <Field label="Vault passphrase" help="At least 12 characters, and different from your password. It can't be recovered if you lose it." type="password" autoComplete="new-password" minLength={12} value={pass} onChange={e => setPass(e.target.value)} required />
          <Field label="Passphrase again" type="password" autoComplete="new-password" value={again} onChange={e => setAgain(e.target.value)} required />
          {error && <Note tone="bad">{error}</Note>}
          <Button type="submit" disabled={busy}>Set passphrase</Button>
        </form>
      )}
      {v.hasPassphrase && !v.unlocked && (
        <form onSubmit={form(send('unlock', { passphrase: pass }))}>
          <Field label="Vault passphrase" type="password" autoComplete="off" value={pass} onChange={e => setPass(e.target.value)} required />
          {error && <Note tone="bad">{error}</Note>}
          <Button type="submit" disabled={busy}>Unlock for 15 minutes</Button>
        </form>
      )}
      {v.unlocked && <><p>Locks again at {new Date(v.until! * 1000).toLocaleTimeString([], { timeStyle: 'short' })}.</p>{error && <Note tone="bad">{error}</Note>}<Button disabled={busy} onClick={() => run(send('lock'))}>Lock now</Button></>}
    </Card>
  )
}

export function Activity() {
  const [list, setList] = useState<AuditEntry[]>()
  const [more, setMore] = useState(false)
  const [check, setCheck] = useState<{ ok: boolean; brokenAt: number }>()
  const { busy, error, run } = useAction()
  const load = (before = 0) => run(async () => {
    const next = await api<AuditEntry[]>('GET', '/audit?before=' + before)
    setList(l => (before ? [...(l ?? []), ...next] : next))
    setMore(next.length === 100)
  })
  useEffect(() => { void load() }, []) // eslint-disable-line
  return (
    <>
      <div className="head"><div><h1>Activity</h1><p>Every sign-in and every change, newest first</p></div>
        <Button disabled={busy} onClick={() => run(async () => setCheck(await api('GET', '/audit/verify')))}>Check for tampering</Button></div>
      {error && <Note tone="bad">{error}</Note>}
      {check && (check.ok ? <Note tone="ok">No entry has been changed or removed from the middle of the log.</Note> : <Note tone="bad">Entry {check.brokenAt} doesn't fit the one before it. The log was changed outside the controller.</Note>)}
      {list && (
        <Card title="Log" className="flush">
          <table>
            <thead><tr><th>When</th><th>What</th><th>Result</th><th className="hide">Who</th></tr></thead>
            <tbody>{list.map(e => (
              <tr key={e.id}>
                <td className="nowrap">{when(e.at)}</td>
                <td><b>{e.action}</b>{e.target && ' ' + e.target}{e.detail && <div className="m">{e.detail}</div>}</td>
                <td>{e.result === 'ok' ? <Tag tone="ok">Done</Tag> : <Tag tone="bad">Failed</Tag>}</td>
                <td className="hide">{e.actor}<div className="m">{e.ip}</div></td>
              </tr>
            ))}</tbody>
          </table>
        </Card>
      )}
      {more && <Button disabled={busy} onClick={() => load(list!.at(-1)!.id)}>Show older</Button>}
    </>
  )
}

export function Themes() {
  const [now, setNow] = useState(currentTheme)
  const [fx, setFx] = useState(effectsOn)
  const [q, setQ] = useState('')
  const [group, setGroup] = useState('')
  const pick = (id: string) => { chooseTheme(id); setNow(id) }
  const shown = themes.filter(t => (!group || t.group === group) && (t.name + t.group + t.note + t.scheme).toLowerCase().includes(q.trim().toLowerCase()))
  const groups = [...new Set(themes.map(t => t.group))]
  return (
    <>
      <div className="head"><div><h1>Themes</h1><p>{themes.length} looks. Your choice is saved on this device.</p></div>
        <div className="row">
          <Button onClick={() => { const o = shown.filter(t => t.id !== now); if (o.length) pick(o[Math.floor(Math.random() * o.length)].id) }}>Surprise me</Button>
          <Button aria-pressed={fx} onClick={() => { chooseEffects(!fx); setFx(!fx) }}>Effects: {fx ? 'on' : 'off'}</Button>
        </div></div>
      <Card title="Find a theme">
        <Field label="Search" type="search" value={q} onChange={e => setQ(e.target.value)} />
        <div className="row">{['', ...groups].map(g => <Button key={g} className={g === group ? 'main' : ''} aria-pressed={g === group} onClick={() => setGroup(g)}>{g || 'All'}</Button>)}</div>
      </Card>
      {groups.map(g => {
        const l = shown.filter(t => t.group === g)
        return l.length > 0 && (
          <section key={g}>
            <h2 className="onbg">{g}</h2>
            <div className="swatches">{l.map(t => (
              <div key={t.id} className={'swatch' + (t.id === now ? ' on' : '')}>
                <button type="button" data-theme-id={t.id} aria-pressed={t.id === now} title={t.note} onClick={() => pick(t.id)}>
                  <b>{t.name}</b><small>{t.note}</small>
                  <span><i className="c1" /><i className="c2" /><i className="c3" /><i className="c4" /></span>
                </button>
              </div>
            ))}</div>
          </section>
        )
      })}
      {shown.length === 0 && <p className="onbg">No theme matches that.</p>}
    </>
  )
}
