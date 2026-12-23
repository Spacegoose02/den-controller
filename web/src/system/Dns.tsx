import { useEffect, useState, type FormEvent } from 'react'
import { api, type System } from '../api'
import type { Section } from '../extend'
import { ago, Button, Card, Dialog, Field, Note, Tag, useAction } from '../ui'
import './Dns.css'

type Name = { name: string; type: string; value: string; zone?: string; off?: boolean; fixed?: boolean }
type Change = { do: string; minutes?: number; name?: string; type?: string; value?: string; new?: string }
type View = {
  version?: string; can: string[]; blocking: 'on' | 'paused' | 'off' | 'unknown'; until?: number; queries: number; stopped: number
  zones: string[]; names: Name[]; blocked: string[]; allowed: string[]; notes: string[]
  changes: { id: number; at: number; text: string }[]
}
type Ask = { title: string; text: string; button: string; change: Change }

export const section: Section = { order: 40, shows: s => s.control && ['technitium', 'adguard'].includes(s.kind), Component: Dns }

const clock = (t: number) => new Date(t * 1000).toLocaleTimeString([], { timeStyle: 'short' })
const shown = 50

function Dns({ s }: { s: System }) {
  const [v, setV] = useState<View>()
  const [ask, setAsk] = useState<Ask>()
  const [edit, setEdit] = useState<Name>()
  const { busy, error, run, clear } = useAction()
  const at = `/systems/${s.id}/dns`
  // With an open vault this shows right away. Otherwise wait for the button instead of asking for a passphrase.
  useEffect(() => { api<View>('GET', at, undefined, true).then(setV, () => {}) }, [at])
  // Show the end of a pause when it comes.
  const until = v?.blocking === 'paused' ? v.until : undefined
  useEffect(() => {
    if (!until) return
    const t = setTimeout(() => { api<View>('GET', at, undefined, true).then(setV, () => setV(undefined)) }, Math.max(0, until * 1000 - Date.now()) + 3000)
    return () => clearTimeout(t)
  }, [at, until])

  const open = () => run(async () => setV(await api<View>('GET', at)))
  const send = async (change: Change) => {
    const ok = await run(async () => setV(await api<View>('POST', at, change)))
    if (ok) { setAsk(undefined); setEdit(undefined) }
    return ok
  }
  const undo = (id: number) => run(async () => setV(await api<View>('POST', at + '/undo', { id })))

  if (!v) {
    return (
      <Card title="Names and blocking">
        <p>See and change local names, block lists and pauses. This opens with your vault passphrase.</p>
        {error && <Note tone="bad">{error}</Note>}
        <Button look="main" icon="key" disabled={busy} onClick={open}>{busy ? 'Opening…' : 'Open'}</Button>
      </Card>
    )
  }
  const can = (x: string) => v.can.includes(x)
  const question = (a: Ask) => { clear(); setAsk(a) }
  return (
    <>
      {error && !ask && !edit && <Note tone="bad">{error}</Note>}
      <Card title="Blocking" side={!s.status.data?.version && v.version && 'Version ' + v.version}>
        <div className="lr wrap">
          {v.blocking === 'on' ? <Tag tone="ok">On</Tag>
            : v.blocking === 'paused' ? <Tag tone="warn" icon="idle">Paused until {clock(v.until!)}</Tag>
              : v.blocking === 'off' ? <Tag tone="warn">Off</Tag>
                : <Tag tone="idle" icon="info">Not shown to this credential</Tag>}
          {v.queries >= 0 && <span className="m">{v.queries.toLocaleString()} {v.queries === 1 ? 'question' : 'questions'}, {v.stopped.toLocaleString()} blocked{v.queries > 0 && ` (${Math.round(v.stopped / v.queries * 100)}%)`}</span>}
        </div>
        {v.notes.length > 0 && <ul className="notes m">{v.notes.map(n => <li key={n}>{n}</li>)}</ul>}
        <div className="row">
          {can('pause') && v.blocking === 'on' && [5, 30, 60].map(m => <Button key={m} icon="idle" disabled={busy} onClick={() => send({ do: 'pause', minutes: m })}>Pause {m === 60 ? '1 hour' : m + ' min'}</Button>)}
          {can('resume') && (v.blocking === 'paused' || v.blocking === 'off') && <Button look="main" icon="play" disabled={busy} onClick={() => send({ do: 'resume' })}>Turn blocking on</Button>}
          {can('flush') && <Button icon="sync" disabled={busy} onClick={() => send({ do: 'flush' })}>Clear cache</Button>}
          <Button icon="sync" disabled={busy} onClick={open}>Look again</Button>
        </div>
      </Card>

      {v.changes.length > 0 && (
        <Card title="Changes you can undo">
          <ul className="list">{v.changes.map(c => (
            <li key={c.id}><span>{c.text}<span className="m"> · {ago(c.at)}</span></span><Button disabled={busy} aria-label={'Undo: ' + c.text} onClick={() => undo(c.id)}>Undo</Button></li>
          ))}</ul>
          <p className="m">The list is kept until the controller restarts. The activity log keeps everything.</p>
        </Card>
      )}

      <Names v={v} busy={busy} send={send} change={n => { clear(); setEdit(n) }}
        remove={n => question({ title: `Remove ${n.name}?`, text: `Devices can no longer find ${n.value} by this name. Some remember the old answer for a while.`, button: 'Remove', change: { do: 'remove', name: n.name, type: n.type, value: n.value } })} />
      <Domains v={v} busy={busy} send={send} question={question} />

      {ask && (
        <Dialog title={ask.title} onClose={() => setAsk(undefined)}>
          <p>{ask.text}</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="danger" disabled={busy} onClick={() => send(ask.change)}>{ask.button}</Button><Button onClick={() => setAsk(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
      {edit && <Edit n={edit} busy={busy} error={error} send={send} close={() => setEdit(undefined)} />}
    </>
  )
}

function Edit({ n, busy, error, send, close }: { n: Name; busy: boolean; error: string; send: (c: Change) => Promise<boolean>; close: () => void }) {
  const [value, setValue] = useState(n.value)
  return (
    <Dialog title={`Change ${n.name}`} onClose={close}>
      <form onSubmit={e => { e.preventDefault(); if (!busy) void send({ do: 'edit', name: n.name, type: n.type, value: n.value, new: value }) }}>
        <p>Devices that use this name go to the new place. Some remember the old answer for a while.</p>
        <Field label={n.type === 'CNAME' ? 'Same as' : 'Address'} value={value} onChange={e => setValue(e.target.value)} autoCapitalize="none" spellCheck={false} required />
        {error && <Note tone="bad">{error}</Note>}
        <div className="row"><Button type="submit" look="main" disabled={busy}>Save</Button><Button onClick={close}>Cancel</Button></div>
      </form>
    </Dialog>
  )
}

const typeOf = (value: string) => /^[\d.]+$/.test(value) ? 'A' : value.includes(':') ? 'AAAA' : 'CNAME'

function Names({ v, busy, send, change, remove }: { v: View; busy: boolean; send: (c: Change) => Promise<boolean>; change: (n: Name) => void; remove: (n: Name) => void }) {
  const [find, setFind] = useState('')
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const all = [...v.names].sort((a, b) => a.name.localeCompare(b.name) || a.value.localeCompare(b.value))
  const list = all.filter(n => (n.name + ' ' + n.value).includes(find.trim().toLowerCase()))
  const add = async (e: FormEvent) => {
    e.preventDefault()
    if (!busy && await send({ do: 'add', name, type: typeOf(value.trim()), value })) { setName(''); setValue('') }
  }
  return (
    <Card title="Local names" side={String(v.names.length)} className="flush">
      <div className="pad">
        {v.can.includes('add') && (
          <form className="dns-add" onSubmit={add}>
            <Field label="Name" value={name} onChange={e => setName(e.target.value)} placeholder={'nas.' + (v.zones[0] ?? 'home.arpa')} autoCapitalize="none" spellCheck={false} required />
            <Field label="Points to" value={value} onChange={e => setValue(e.target.value)} placeholder="192.168.1.10" autoCapitalize="none" spellCheck={false} required />
            <Button type="submit" look="main" icon="plus" disabled={busy}>Add</Button>
          </form>
        )}
        {all.length > 10 && <Field label="Find" type="search" value={find} onChange={e => setFind(e.target.value)} />}
        {list.length === 0 && <p className="m">{all.length ? 'Nothing matches.' : 'No local names yet.'}</p>}
      </div>
      {list.length > 0 && (
        <table>
          <thead><tr><th>Name</th><th>Points to</th>{v.can.includes('edit') && <th className="r">Actions</th>}</tr></thead>
          <tbody>{list.slice(0, shown).map((n, i) => (
            <tr key={i + n.name + n.type + n.value}>
              <td><b>{n.name}</b>{n.off && <> <Tag tone="idle">Switched off</Tag></>}</td>
              <td><span className="num">{n.value}</span></td>
              {v.can.includes('edit') && <td className="r">{!n.fixed && !n.off && (
                <div className="dns-acts">
                  <Button disabled={busy} aria-label={'Change ' + n.name} onClick={() => change(n)}>Change</Button>
                  <Button disabled={busy} aria-label={'Remove ' + n.name} onClick={() => remove(n)}>Remove</Button>
                </div>
              )}</td>}
            </tr>
          ))}</tbody>
        </table>
      )}
      {list.length > shown && <p className="pad m">Showing {shown} of {list.length}. Use Find to see the others.</p>}
    </Card>
  )
}

function Domains({ v, busy, send, question }: { v: View; busy: boolean; send: (c: Change) => Promise<boolean>; question: (a: Ask) => void }) {
  const [name, setName] = useState('')
  const [find, setFind] = useState('')
  const all = [...v.blocked.map(d => ({ d, allow: false })), ...v.allowed.map(d => ({ d, allow: true }))].sort((a, b) => a.d.localeCompare(b.d))
  const list = all.filter(x => x.d.includes(find.trim().toLowerCase()))
  const d = name.trim().toLowerCase()
  return (
    <Card title="Blocked and allowed domains" side={String(all.length)} className="flush">
      <div className="pad">
        {(v.can.includes('block') || v.can.includes('allow')) && (
          <form className="dns-add one" onSubmit={e => e.preventDefault()}>
            <Field label="Domain" help="Every name under it counts too" value={name} onChange={e => setName(e.target.value)} placeholder="ads.example.com" autoCapitalize="none" spellCheck={false} />
            {v.can.includes('block') && <Button icon="bad" disabled={busy || !d} onClick={() => question({ title: `Block ${d}?`, text: `Nothing on your network can open ${d} or any name under it, unless you allow that name.`, button: 'Block', change: { do: 'block', name: d } })}>Block</Button>}
            {v.can.includes('allow') && <Button icon="ok" disabled={busy || !d} onClick={async () => { if (await send({ do: 'allow', name: d })) setName('') }}>Always allow</Button>}
          </form>
        )}
        {all.length > 10 && <Field label="Find" type="search" value={find} onChange={e => setFind(e.target.value)} />}
        <p className="m">{all.length === 0 ? "You haven't blocked or allowed any domains yourself. " : ''}Block lists you subscribed to work as well, and aren&apos;t shown here.</p>
      </div>
      {list.length > 0 && (
        <table>
          <thead><tr><th>Domain</th><th>Rule</th><th className="r">Actions</th></tr></thead>
          <tbody>{list.slice(0, shown).map(x => (
            <tr key={x.d + x.allow}>
              <td><b>{x.d}</b></td>
              <td>{x.allow ? <Tag tone="ok">Allowed</Tag> : <Tag tone="bad">Blocked</Tag>}</td>
              <td className="r">{v.can.includes(x.allow ? 'unallow' : 'unblock') && <Button disabled={busy} aria-label={'Remove the rule for ' + x.d} onClick={() => send({ do: x.allow ? 'unallow' : 'unblock', name: x.d })}>Remove</Button>}</td>
            </tr>
          ))}</tbody>
        </table>
      )}
      {list.length > shown && <p className="pad m">Showing {shown} of {list.length}. Use Find to see the others.</p>}
    </Card>
  )
}
