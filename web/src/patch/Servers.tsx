import { useState, type ReactNode } from 'react'
import { api } from '../api'
import { Script } from '../Script'
import { Button, Card, Dialog, Field, Note, Tag, useAction, when } from '../ui'
import './patch.css'
import type { Access, Item, Patch, Run, Server } from './types'

const took = (s: number) => s < 90 ? `${s} s` : `${Math.round(s / 60)} min`
const itemTag: Record<Item['state'], ReactNode> = {
  waiting: <Tag tone="idle">Waiting</Tag>,
  running: <Tag tone="info" icon="sync">Working</Tag>,
  done: <Tag tone="ok">Done</Tag>,
  skipped: <Tag tone="idle">Skipped</Tag>,
  failed: <Tag tone="bad">Failed</Tag>,
}
const runTag: Record<Run['state'], ReactNode> = {
  running: <Tag tone="info" icon="sync">Running</Tag>,
  done: <Tag tone="ok">Done</Tag>,
  failed: <Tag tone="bad">Failed</Tag>,
  stopped: <Tag tone="idle">Stopped</Tag>,
}

const Items = ({ r }: { r: Run }) => (
  <ol className="patch-items">{r.items.map((x, i) => (
    <li key={i}>
      <div className="lr"><b>{x.name}</b>{itemTag[x.state]}</div>
      {x.detail && <div>{x.detail}</div>}
      {x.log && <details><summary>Log</summary><pre className="patch-log" tabIndex={0} aria-label={`Log of ${x.name}`}>{x.log}</pre></details>}
    </li>
  ))}</ol>
)

export function RunCard({ r, load }: { r: Run; load: () => Promise<void> }) {
  const { busy, error, run } = useAction()
  return (
    <Card title={r.title} side={runTag[r.state]}>
      <div role="status"><Items r={r} /></div>
      {error && <Note tone="bad">{error}</Note>}
      <div className="row"><Button disabled={busy} onClick={() => run(async () => { await api('POST', '/patch/stop'); await load() })}>Stop after this one</Button></div>
      <p className="m">What has begun is finished, because a half installed update can break a server.</p>
    </Card>
  )
}

export const Runs = ({ p }: { p: Patch }) => {
  const runs = p.runs.filter(r => r.id !== p.active?.id)
  return runs.length > 0 && (
    <Card title="Last runs">{runs.map(r => (
      <details key={r.id}>
        <summary>{runTag[r.state]} <b>{r.title}</b> <span className="m">{when(r.began)}{r.ended ? `, took ${took(r.ended - r.began)}` : ''}{r.actor === 'schedule' && ', on schedule'}</span></summary>
        {r.message && <p>{r.message}.</p>}
        <Items r={r} />
      </details>
    ))}</Card>
  )
}

/** Installs updates on servers, or only restarts them. */
export function InstallDialog({ group, servers, close, load }: { group: 'security' | 'system' | 'restart'; servers: Server[]; close: () => void; load: () => Promise<void> }) {
  const [skip, setSkip] = useState<string[]>([])
  const [restart, setRestart] = useState(false)
  const { busy, error, run } = useAction()
  const chosen = servers.filter(s => !skip.includes(s.id))
  const only = servers.length === 1 ? servers[0] : undefined
  const go = async () => {
    if (await run(async () => { await api('POST', '/patch/runs', { group, restart, servers: chosen.map(s => s.id) }); await load() })) close()
  }
  const verb = group === 'restart' ? 'Restart' : 'Install'
  const what = group === 'security' ? 'security fixes' : 'system updates'
  const down = group === 'restart' || restart
  return (
    <Dialog title={group === 'restart' ? `Restart ${only?.name}?` : `Install ${what}${only ? ` on ${only.name}` : ''}?`} onClose={close}>
      {!only && <fieldset><legend>Servers</legend><div className="updates-picks">{servers.map(s => (
        <label key={s.id} className="check"><input type="checkbox" checked={!skip.includes(s.id)} onChange={e => setSkip(e.target.checked ? skip.filter(x => x !== s.id) : [...skip, s.id])} />{s.name}</label>
      ))}</div></fieldset>}
      {group === 'security' && <p>Only the packages that the server marks as security fixes, and what they need.</p>}
      {group === 'system' && <p>Everything that waits on the server, its security fixes included, because these packages depend on each other.</p>}
      {group !== 'restart' && <>
        <p>The servers go one after another. If one fails, the ones after it stay as they are. Your own changes to settings files are kept. An update that would remove a package isn't installed.</p>
        <label className="check"><input type="checkbox" checked={restart} onChange={e => setRestart(e.target.checked)} />Restart a server if its update needs it</label>
      </>}
      {down && <Note tone="warn">Everything on {only ? only.name : 'a server'} stops during a restart. The controller waits until it is back and runs what it ran before{!only && ', then goes on to the next one'}.</Note>}
      {down && chosen.some(s => s.host || s.carrier) && <Note tone="warn">This controller runs on {chosen.filter(s => s.host || s.carrier).map(s => s.name).join(' and ')}. It goes last, and this page is gone until it is back.</Note>}
      {error && <Note tone="bad">{error}</Note>}
      <div className="row"><Button look={down ? 'danger' : 'main'} disabled={busy || !chosen.length} onClick={go}>{verb}</Button><Button onClick={close}>Cancel</Button></div>
    </Dialog>
  )
}

/** Which servers can be updated from here, and those that wait for a restart. */
export function Servers({ p, setup, restart }: { p: Patch; setup: (system: string) => void; restart: (s: Server) => void }) {
  if (!p.access.length) return null
  return (
    <Card title="Server access">
      <p>To install updates on a server, the controller needs a key that can only install that server's own updates and restart it. A Proxmox cluster needs one setup for all of its nodes.</p>
      <ul className="list">{p.access.map(a => {
        const mine = p.servers.filter(s => s.system === a.system)
        const failed = mine.filter(s => a.ready && (s.error || !s.ready))
        return (
          <li key={a.system} className="patch-server">
            <div>
              <b>{a.name}</b> <span className="m">{a.kindName}</span>
              <div className="row">
                {a.ready ? a.error || failed.length ? <Tag tone="warn">Needs a look</Tag> : <Tag tone="ok">Access works</Tag> : a.address ? <Tag tone="warn">Access isn't finished</Tag> : <Tag tone="idle">No access</Tag>}
              </div>
              {a.ready && a.error && <div>{a.error}</div>}
              {failed.map(s => <div key={s.id}>{s.name}: {s.error || 'not found yet. Check the access again'}</div>)}
              {mine.filter(s => s.ready && s.report.restart).map(s => (
                <div key={s.id} className="row"><Tag tone="warn">{s.name} needs a restart to use its new kernel</Tag><Button disabled={!!p.active} onClick={() => restart(s)}>Restart</Button></div>
              ))}
            </div>
            <Button onClick={() => setup(a.system)}>{a.ready ? 'Access' : 'Set up access'}</Button>
          </li>
        )
      })}</ul>
    </Card>
  )
}

export function AccessDialog({ a, close, load }: { a: Access; close: () => void; load: () => Promise<void> }) {
  const [address, setAddress] = useState(a.address?.replace(/:22$/, '') ?? a.suggested)
  const [again, setAgain] = useState(false)
  const { busy, error, run, form } = useAction()
  const cluster = a.kindName === 'Proxmox VE'
  return (
    <Dialog title={`Update access for ${a.name}`} onClose={close}>
      {!a.address || again ? (
        <form onSubmit={form(async () => { await api('PUT', '/patch/access/' + a.system, { address }); await load(); setAgain(false) })}>
          <p>The controller makes an SSH key that can do three things: look at the updates that wait, install them, and restart the server. It works while the vault is locked, so that updates can run at night.</p>
          {cluster && <p>One setup covers every node of the cluster.</p>}
          <Field label="Address for SSH" help={cluster ? 'The address of one node' : undefined} autoComplete="off" spellCheck={false} autoCapitalize="none" value={address} onChange={e => setAddress(e.target.value)} required />
          {again && <Note tone="warn">The old key stops working here. Remove its line, which ends in den-controller-update, from /root/.ssh/authorized_keys on the server.</Note>}
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button type="submit" look="main" disabled={busy}>{busy ? 'Connecting…' : 'Make the key'}</Button><Button onClick={close}>Cancel</Button></div>
        </form>
      ) : <>
        {a.ready && !a.error ? <Note tone="ok">It works. The key can install updates and restart the server, and nothing else.</Note> : <>
          <p>1. Open a terminal as root on {cluster ? `the node at ${address}` : a.name}, and paste all of this:</p>
          <div className="updates-command"><Script text={a.command!} /></div>
          <p>2. It ends with a few fingerprints. One of them has to be this one. If none is, another machine answered: stop here.</p>
          <code className="patch-print">{a.fingerprint}</code>
          <p>3. Check it. This installs nothing.{cluster && ' It takes a few seconds for each node.'}</p>
        </>}
        {(error || a.error) && <Note tone="bad">{error || a.error}</Note>}
        <div className="row">
          <Button look={a.ready ? undefined : 'main'} disabled={busy} onClick={() => run(async () => { try { await api('POST', `/patch/access/${a.system}/check`) } finally { await load() } })}>{busy ? 'Checking…' : 'Check'}</Button>
          <Button onClick={() => setAgain(true)}>Make a new key</Button>
          <Button disabled={busy} onClick={() => run(async () => { await api('DELETE', '/patch/access/' + a.system); await load(); close() })}>Remove</Button>
          <Button onClick={close}>Close</Button>
        </div>
      </>}
    </Dialog>
  )
}
