import { useEffect, useState } from 'react'
import { api, type SystemUpdates, type Update } from '../api'
import type { Page } from '../extend'
import './Updates.css'
import { Script } from '../Script'
import { ago, Button, Card, Dialog, Note, Tag, useAction } from '../ui'

export const page: Page = { id: 'updates', name: 'Updates', icon: 'up', order: 50, Component: Updates }


/** One line on the page: an update, or the part of a server's packages that belongs in this group. */
type Row = { s: SystemUpdates; u: Update }
type Group = { id: 'security' | 'system' | 'docker' | 'plugin'; name: string; about: string; none: string }
// Each group installs only its own updates. In the order they matter.
const groups: Group[] = [
  { id: 'security', name: 'Security', about: 'Fixes that a server marks as security. Install these first. System releases and Proxmox packages can hold security fixes too, but those systems don\'t mark them.', none: 'No marked security fixes' },
  { id: 'system', name: 'System', about: 'Operating systems, firmware and the other server packages. These can need a restart, so you install them on the system itself.', none: 'No system updates' },
  { id: 'docker', name: 'Docker', about: 'Containers and apps. Updating one doesn\'t touch the server under it.', none: 'No container or app updates' },
  { id: 'plugin', name: 'Plugins', about: 'Add-ons for Unraid, Procyon and other systems. You install them on the system itself.', none: 'No plugin updates' },
]

/** Splits a server's packages into security fixes and the rest. */
function split(s: SystemUpdates, u: Update): [Group['id'], Row][] {
  if (u.kind === 'plugin') return [['plugin', { s, u }]]
  if (u.kind === 'container' || u.kind === 'app') return [['docker', { s, u }]]
  if (!u.security || !u.count) return [['system', { s, u }]]
  const part = (security: boolean, count: number): Row => ({ s, u: { ...u, count, security: 0, packages: u.packages?.filter(p => !!p.security === security) } })
  const rest = u.count - u.security
  return [['security', part(true, u.security)], ...(rest > 0 ? [['system', part(false, rest)] as [Group['id'], Row]] : [])]
}

const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`

/** Package names to update by hand on a Procyon server. New ones come along with whatever needs them. */
const names = ({ s, u }: Row) => s.kindName === 'Procyon' && u.kind === 'packages'
  ? (u.packages ?? []).filter(p => p.from && /^[a-z0-9][a-z0-9+.:-]*$/.test(p.name)).map(p => p.name) : []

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
  const rows: Record<Group['id'], Row[]> = { security: [], system: [], docker: [], plugin: [] }
  for (const s of list) for (const u of s.items) for (const [g, r] of split(s, u)) rows[g].push(r)
  const found = groups.filter(g => rows[g.id].length).map(g => g.id === 'plugin' ? plural(rows.plugin.length, 'plugin') : `${rows[g.id].length} ${g.id === 'docker' ? 'Docker' : g.id}`).join(', ')
  const unknown = list.filter(s => !s.goodAt && !s.busy).length
  return (
    <>
      <div className="head">
        <div>
          <h1>Updates</h1>
          <p>{checking ? 'Checking…' : found ? 'Waiting: ' + found : unknown ? 'Some systems could not be checked' : 'No updates found'}</p>
        </div>
        {list.length > 0 && <Button icon="sync" disabled={busy || checking} onClick={() => run(async () => { await api('POST', '/updates/check'); await load() })}>Check now</Button>}
      </div>
      {(problem || error) && <Note tone="bad">{problem || error}</Note>}
      {list.length === 0 && <Card title="Nothing to check yet"><p>Connect a system first. The controller then looks for updates every hour.</p><a className="btn main" href="#//add">Add a system</a></Card>}
      {list.length > 0 && <>
        {groups.map(g => <GroupCard key={g.id} g={g} rows={rows[g.id]} list={list} reload={load} />)}
        <Checks list={list} />
      </>}
    </>
  )
}

function GroupCard({ g, rows, list, reload }: { g: Group; rows: Row[]; list: SystemUpdates[]; reload: () => Promise<void> }) {
  const [ask, setAsk] = useState<Row[]>()
  const [how, setHow] = useState<Row>()
  const [skip, setSkip] = useState<string[]>([])
  const { busy, error, run, clear } = useAction()
  const key = ({ s, u }: Row) => s.id + ' ' + u.id
  const job = ({ s, u }: Row) => s.jobs?.find(j => j.guest === u.id && !j.error)
  const can = ({ s, u }: Row) => s.control && !!u.can
  const ready = rows.filter(r => can(r) && !job(r))
  const off = list.filter(s => !s.control && rows.some(r => r.s === s && r.u.can))
  const failed = g.id === 'docker' ? list.flatMap(s => (s.jobs ?? []).filter(j => j.action === 'update' && j.error).map(j => ({ s, j }))) : []
  const start = (l: Row[]) => { clear(); setSkip([]); setAsk(l) }
  const chosen = ask?.filter(r => !skip.includes(key(r))) ?? []
  // One request at a time, so that the vault asks for its passphrase only once.
  const install = async () => {
    const ok = await run(async () => {
      try {
        for (const { s, u } of chosen) await api('POST', `/systems/${s.id}/actions`, { guest: u.id, action: 'update' })
      } finally { await reload() }
    })
    if (ok) setAsk(undefined)
  }
  const sorted = [...rows].sort((a, b) => a.s.name.localeCompare(b.s.name) || a.u.name.localeCompare(b.u.name))
  return (
    <Card title={g.name} side={rows.length ? plural(rows.length, 'update') : ''} className="flush">
      <div className="pad">
        <p className="m">{g.about}</p>
        {rows.length === 0 && <Tag tone="info">{list.some(s => s.busy) ? 'Checking…' : g.none}</Tag>}
        {ready.length > 1 && <div className="row"><Button look="main" icon="up" onClick={() => start(ready)}>Update several</Button></div>}
        {failed.map(({ s, j }) => <Note key={s.id + j.guest} tone="bad">{j.name} on {s.name} wasn't updated properly. {j.error}.</Note>)}
        {off.map(s => <p key={s.id}><a href={`#//system/${s.id}/controls`}>Turn on controls for {s.name}</a> to update its {g.id === 'docker' ? 'containers and apps' : 'updates'} from here.</p>)}
      </div>
      {rows.length > 0 && (
        <table>
          <thead><tr><th>Name</th><th className="hide">System</th><th>New version</th><th className="r">Install</th></tr></thead>
          <tbody>{sorted.map(r => {
            const { s, u } = r
            return (
              <tr key={key(r)}>
                <td><b>{u.name}</b><div className="m only-phone">{s.name}</div>{u.note && <div className="m">{u.note}</div>}</td>
                <td className="hide"><a href={'#//system/' + s.id}>{s.name}</a></td>
                <td><Version u={u} /></td>
                <td className="r">{job(r) ? <Tag tone="info" icon="sync">{job(r)!.waiting ? 'Waiting' : 'Updating…'}</Tag>
                  : can(r) ? <div className="acts"><Button icon="up" title="Update" aria-label={`Update ${u.name} on ${s.name}`} onClick={() => start([r])}><span>Update</span></Button></div>
                    : names(r).length > 0 ? <div className="acts"><Button aria-label={`How to update ${u.name} on ${s.name}`} onClick={() => setHow(r)}>How</Button></div>
                      : !u.can && <a href={s.url} target="_blank" rel="noreferrer" aria-label={`Open ${s.name} to update ${u.name}`}>Open</a>}</td>
              </tr>
            )
          })}</tbody>
        </table>
      )}
      {how && (
        <Dialog title={`${g.name} updates on ${how.s.name}`} onClose={() => setHow(undefined)}>
          <p>Paste this into a terminal on {how.s.name}. It updates only the packages in this group, and whatever they need.</p>
          <div className="updates-command"><Script text={'sudo apt install --only-upgrade ' + names(how).join(' ')} /></div>
          {how.u.count! > (how.u.packages?.length ?? 0) && <p>There are more than fit in one list. Run this first, then check again for the rest.</p>}
          <div className="row"><Button onClick={() => setHow(undefined)}>Close</Button></div>
        </Dialog>
      )}
      {ask && (
        <Dialog title={ask.length === 1 ? `Update ${ask[0].u.name}?` : 'Which ones?'} onClose={() => setAsk(undefined)}>
          {ask.length > 1 && <>
            <p>Only {g.name} updates are here. The ones on the same system are updated one after another.</p>
            <fieldset><legend>Updates to install</legend><div className="updates-picks">{ask.map(r => (
              <label key={key(r)} className="check"><input type="checkbox" checked={!skip.includes(key(r))} onChange={e => setSkip(e.target.checked ? skip.filter(x => x !== key(r)) : [...skip, key(r)])} /><span>{r.u.name} <span className="m">on {r.s.name}</span></span></label>
            ))}</div></fieldset>
          </>}
          <p>{ask.length === 1 ? 'It stops' : 'Each one stops'} for a moment while the new version starts.</p>
          {[...new Set(chosen.map(r => r.s.installNote).filter(Boolean))].map(n => <p key={n}>{n}</p>)}
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="main" disabled={busy || !chosen.length} onClick={install}>{ask.length === 1 ? 'Update' : `Update ${chosen.length}`}</Button><Button onClick={() => setAsk(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
    </Card>
  )
}

/** Which systems were asked, and what they couldn't tell. */
function Checks({ list }: { list: SystemUpdates[] }) {
  return (
    <Card title="What was checked">
      {list.map(s => (
        <div key={s.id} className="updates-system">
          <div className="lr wrap"><a href={'#//system/' + s.id}><b>{s.name}</b></a><span className="m">{s.busy ? 'Checking…' : s.goodAt ? 'Checked ' + ago(s.goodAt) : 'Not checked yet'}</span></div>
          {s.error && <Note tone="bad">Couldn't check: {s.error}.{s.goodAt && ' The list is from the last check that worked.'}</Note>}
          {s.notes.length > 0 && <ul className="notes m">{s.notes.map(n => <li key={n}>{n}</li>)}</ul>}
        </div>
      ))}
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
          <li key={p.name}><b>{p.name}</b><div className="num m">{p.from ? `${p.from} to ${p.to}` : `${p.to}, new`}</div></li>
        ))}</ul>
        {u.count > (u.packages?.length ?? 0) && <p className="m">And {u.count - (u.packages?.length ?? 0)} more.</p>}
      </details>
    </>
  )
}
