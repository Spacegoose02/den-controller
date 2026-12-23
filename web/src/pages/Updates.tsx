import { useEffect, useState } from 'react'
import { api, type SystemUpdates, type Update } from '../api'
import type { Page } from '../extend'
import { ago, Button, Card, Dialog, Note, Tag, useAction } from '../ui'

export const page: Page = { id: 'updates', name: 'Updates', icon: 'up', order: 50, Component: Updates }

const words: Record<Update['kind'], string> = { os: 'System', packages: 'Packages', container: 'Container', app: 'App', plugin: 'Plugin' }
const order = Object.keys(words)
const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`

function Updates() {
  const [list, setList] = useState<SystemUpdates[]>()
  const [problem, setProblem] = useState('')
  const { busy, error, run } = useAction()
  const load = async (background = true) => {
    try {
      setList(await api<SystemUpdates[]>('GET', '/updates', undefined, background))
      setProblem('')
    } catch (e) {
      setProblem((e as Error).message)
    }
  }
  const checking = !!list?.some(s => s.busy)
  const working = !!list?.some(s => s.jobs?.some(j => !j.error))
  useEffect(() => { void load(false) }, [])
  useEffect(() => {
    const t = setInterval(() => { if (!document.hidden) void load() }, checking || working ? 1500 : 60_000)
    return () => clearInterval(t)
  }, [checking, working])
  if (!list) return problem ? <Note tone="bad">{problem}</Note> : <p className="onbg">Loading…</p>
  const total = list.reduce((n, s) => n + s.items.length, 0)
  const unknown = list.filter(s => !s.goodAt && !s.busy).length
  return (
    <>
      <div className="head">
        <div>
          <h1>Updates</h1>
          <p>{checking ? 'Checking…' : total ? `${plural(total, 'update')} on ${plural(list.filter(s => s.items.length).length, 'system')}` : unknown ? 'Some systems could not be checked' : 'No updates found'}</p>
        </div>
        {list.length > 0 && <Button icon="sync" disabled={busy || checking} onClick={() => run(async () => { await api('POST', '/updates/check'); await load() })}>Check now</Button>}
      </div>
      {(problem || error) && <Note tone="bad">{problem || error}</Note>}
      {list.length === 0 && <Card title="Nothing to check yet"><p>Connect a system first. The controller then looks for updates every hour.</p><a className="btn main" href="#//add">Add a system</a></Card>}
      {list.map(s => <SystemCard key={s.id} s={s} reload={load} />)}
    </>
  )
}

function SystemCard({ s, reload }: { s: SystemUpdates; reload: () => Promise<void> }) {
  const [ask, setAsk] = useState<Update[]>()
  const { busy, error, run, clear } = useAction()
  const job = (u: Update) => s.jobs?.find(j => j.guest === u.id && !j.error)
  const ready = s.control ? s.items.filter(u => u.can && !job(u)) : []
  const others = s.items.some(u => !u.can)
  const start = (l: Update[]) => { clear(); setAsk(l) }
  // One at a time, so that the vault asks for its passphrase only once.
  const install = async () => {
    const ok = await run(async () => {
      try {
        for (const u of ask!) await api('POST', `/systems/${s.id}/actions`, { guest: u.id, action: 'update' })
      } finally { await reload() }
    })
    if (ok) setAsk(undefined)
  }
  const items = [...s.items].sort((a, b) => order.indexOf(a.kind) - order.indexOf(b.kind) || a.name.localeCompare(b.name))
  return (
    <Card title={<a href={'#//system/' + s.id}>{s.name}</a>} side={s.busy ? 'Checking…' : s.goodAt ? 'Checked ' + ago(s.goodAt) : ''} className="flush">
      {items.length > 0 && (
        <table>
          <thead><tr><th>Name</th><th className="hide">Type</th><th>New version</th>{s.control && <th className="r">Install</th>}</tr></thead>
          <tbody>{items.map(u => (
            <tr key={u.id}>
              <td><b>{u.name}</b><div className="m only-phone">{words[u.kind]}</div>{u.note && <div className="m">{u.note}</div>}</td>
              <td className="hide">{words[u.kind]}</td>
              <td><Version u={u} /></td>
              {s.control && <td className="r">{job(u)
                ? <Tag tone="info" icon="sync">{job(u)!.waiting ? 'Waiting' : 'Updating…'}</Tag>
                : u.can && <div className="acts"><Button icon="up" title="Update" aria-label={'Update ' + u.name} onClick={() => start([u])}><span>Update</span></Button></div>}</td>}
            </tr>
          ))}</tbody>
        </table>
      )}
      <div className="pad">
        {s.jobs?.filter(j => j.action === 'update' && j.error).map(j => <Note key={j.guest} tone="bad">{j.name} wasn't updated properly. {j.error}.</Note>)}
        {ready.length > 1 && <div className="row"><Button look="main" icon="up" onClick={() => start(ready)}>Update all {ready.length}</Button></div>}
        {!s.control && s.items.some(u => u.can) && <p><a href={`#//system/${s.id}/controls`}>Turn on controls for {s.name}</a> to install {others ? 'some of these' : 'these'} from here.</p>}
        {s.error && <Note tone="bad">Couldn't check: {s.error}.{s.goodAt && ' The list is from the last check that worked.'}</Note>}
        {items.length === 0 && s.goodAt && <Tag tone={s.notes.length ? 'info' : 'ok'}>No updates found</Tag>}
        {items.length === 0 && !s.goodAt && !s.error && <p className="m">Checking…</p>}
        {s.notes.length > 0 && <ul className="notes m">{s.notes.map(n => <li key={n}>{n}</li>)}</ul>}
        <a href={s.url} target="_blank" rel="noreferrer">Open {s.kindName}{others && (s.items.some(u => u.can) ? ' to install the rest' : ' to install updates')}</a>
      </div>
      {ask && (
        <Dialog title={ask.length === 1 ? `Update ${ask[0].name}?` : `Install ${ask.length} updates on ${s.name}?`} onClose={() => setAsk(undefined)}>
          {ask.length > 1 && <p>{ask.map(u => u.name).join(', ')}. They are updated one after another.</p>}
          <p>{ask.length === 1 ? 'It stops' : 'Each one stops'} for a moment while the new version starts. {s.installNote}</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="main" disabled={busy} onClick={install}>{ask.length === 1 ? 'Update' : 'Install all'}</Button><Button onClick={() => setAsk(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
    </Card>
  )
}

function Version({ u }: { u: Update }) {
  const change = u.to ? <span className="num">{u.from && <span className="m">{u.from} to </span>}{u.to}</span> : null
  if (!u.count) return change ?? <Tag tone="info" icon="up">Available</Tag>
  return (
    <>
      {change && <div>{change}</div>}
      <details>
        <summary>{plural(u.count, 'package')}</summary>
        <ul className="pkgs">{u.packages?.map(p => (
          <li key={p.name}><b>{p.name}</b>{p.security && <> <Tag tone="warn">Security</Tag></>}<div className="num m">{p.from ? `${p.from} to ${p.to}` : `${p.to}, new`}</div></li>
        ))}</ul>
        {u.count > (u.packages?.length ?? 0) && <p className="m">And {u.count - (u.packages?.length ?? 0)} more.</p>}
      </details>
      {!!u.security && <Tag tone="warn">{plural(u.security, 'security update')}</Tag>}
    </>
  )
}
