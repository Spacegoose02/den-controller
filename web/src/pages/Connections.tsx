import { lazy, Suspense, useEffect, useState } from 'react'
import { api } from '../api'
import { ConnectionForm } from '../connections/Form'
import { Files } from '../connections/Files'
import { place, type Connection } from '../connections/types'
import type { Page } from '../extend'
import { Button, Card, Dialog, Note, useAction } from '../ui'
import '../connections/connections.css'

export const page: Page = { id: 'connect', name: 'Connect', icon: { path: 'M4 5h16v14H4zM7 9l3 3-3 3M12 15h5' }, order: 20, Component: Connections }

// The terminal is big, so it loads only when it is needed.
const Terminal = lazy(() => import('../connections/Terminal'))

function Connections({ path }: { path: string[] }) {
  const [list, setList] = useState<Connection[]>()
  const { error, run } = useAction()
  const load = () => run(async () => setList(await api('GET', '/connections')))
  useEffect(() => { void load() }, []) // eslint-disable-line
  if (!list) return error ? <Note tone="bad">{error}</Note> : <p className="onbg">Loading…</p>
  const [, view, id, ...rest] = path
  const done = async () => { await load(); location.hash = '#/connect' }
  if (view === 'add') return <ConnectionForm key={id} kind={id === 'smb' ? 'smb' : 'ssh'} done={done} />
  const one = list.find(c => c.id === id)
  if (view === 'edit' && one) return <ConnectionForm key={id} kind={one.kind} old={one} done={done} />
  if (view === 'terminal' && one?.kind === 'ssh') return <Suspense fallback={<p className="onbg">Loading…</p>}><Terminal key={id} c={one} /></Suspense>
  if (view === 'files' && one?.kind === 'smb') return <Files key={id} c={one} path={rest} />
  return (
    <>
      <div className="head"><div><h1>Connections</h1><p>Terminals and shared folders on your servers</p></div></div>
      {error && <Note tone="bad">{error}</Note>}
      <div className="grid two">
        <List kind="ssh" title="SSH" list={list} reload={load} empty="Save a server here to open a terminal on it. A terminal can do anything its user can, so each one asks that it's you first." />
        <List kind="smb" title="Shared folders (SMB)" list={list} reload={load} empty="Save a server here to browse its shares and download files. The controller never changes or deletes files." />
      </div>
    </>
  )
}

function List({ kind, title, list, empty, reload }: { kind: Connection['kind']; title: string; list: Connection[]; empty: string; reload: () => Promise<unknown> }) {
  const [gone, setGone] = useState<Connection>()
  const { busy, error, run } = useAction()
  const mine = list.filter(c => c.kind === kind)
  return (
    <Card title={title} side={mine.length || ''}>
      {mine.length === 0 && <p>{empty}</p>}
      {mine.length > 0 && <ul className="list">{mine.map(c => (
        <li key={c.id} className="conn-item">
          <div><b>{c.name}</b><div className="m">{place(c)}</div></div>
          <div className="row">
            <a className="btn main" href={`#/connect/${kind === 'ssh' ? 'terminal' : 'files'}/${c.id}`}>{kind === 'ssh' ? 'Open terminal' : 'Browse'}</a>
            <a className="btn" href={'#/connect/edit/' + c.id} aria-label={'Change ' + c.name}>Change</a>
            <Button look="danger" aria-label={'Remove ' + c.name} onClick={() => setGone(c)}>Remove</Button>
          </div>
        </li>
      ))}</ul>}
      <a className={'btn' + (mine.length ? '' : ' main')} href={'#/connect/add/' + kind}>Add {kind === 'ssh' ? 'an SSH' : 'an SMB'} connection</a>
      {gone && (
        <Dialog title={`Remove ${gone.name}?`} onClose={() => setGone(undefined)}>
          <p>The controller forgets this connection and deletes its credential.{kind === 'ssh' && ' Open terminals to it end.'} Nothing on the server changes.</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row">
            <Button look="danger" disabled={busy} onClick={async () => { if (await run(() => api('DELETE', '/connections/' + gone.id))) { setGone(undefined); await reload() } }}>Remove</Button>
            <Button onClick={() => setGone(undefined)}>Keep it</Button>
          </div>
        </Dialog>
      )}
    </Card>
  )
}
