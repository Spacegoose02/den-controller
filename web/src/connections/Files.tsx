import { useEffect, useRef, useState } from 'react'
import { api } from '../api'
import { Button, bytes, Card, Icon, Note, useAction, when } from '../ui'
import { place, type Connection } from './types'

type Entry = { name: string; folder: boolean; size: number; modified: number }

const folder = { path: 'M3 6h7l2 2h9v11H3z' }
const paper = { path: 'M6 3h8l4 4v14H6zM14 3v4h4' }

const plain = (s: string) => { try { return decodeURIComponent(s) } catch { return s } }

/** path is the share and then each folder, as they stand in the address. */
export function Files({ c, path }: { c: Connection; path: string[] }) {
  const [share = '', ...folders] = path.filter(Boolean).map(plain)
  const inside = folders.join('/')
  const [list, setList] = useState<{ entries: Entry[]; more: boolean }>()
  const [filter, setFilter] = useState('')
  const [got, setGot] = useState('')
  const { busy, error, run } = useAction()
  const latest = useRef(0)
  const query = (p: string) => new URLSearchParams({ share, path: p }).toString()
  const load = () => {
    const turn = ++latest.current
    setList(undefined)
    return run(async () => {
      const l = share
        ? await api<{ entries: Entry[]; more: boolean }>('GET', `/connections/${c.id}/files?${query(inside)}`)
        : { more: false, entries: (await api<string[]>('GET', `/connections/${c.id}/shares`)).map(name => ({ name, folder: true, size: 0, modified: 0 })) }
      if (turn === latest.current) setList(l) // a slow answer for the folder before is dropped
    })
  }
  useEffect(() => { setFilter(''); setGot(''); void load() }, [share, inside]) // eslint-disable-line

  const to = (parts: string[]) => `#/connect/files/${c.id}/` + parts.map(encodeURIComponent).join('/')
  const here = share ? [share, ...folders] : []
  const download = (name: string) => run(async () => {
    setGot('')
    const q = query([...folders, name].join('/'))
    await api('GET', `/connections/${c.id}/file?${q}&check=1`) // asks for the passphrase if it has to
    const a = document.createElement('a')
    a.href = `/api/connections/${c.id}/file?${q}`
    a.download = name
    a.click()
    setGot(name)
  })
  const shown = list?.entries.filter(e => e.name.toLowerCase().includes(filter.trim().toLowerCase())) .sort((a, b) => Number(b.folder) - Number(a.folder) || a.name.localeCompare(b.name, undefined, { numeric: true })) ?? []
  return (
    <>
      <div className="head">
        <div><h1>{c.name}</h1><p>{place(c)}</p></div>
        <div className="row"><Button icon="sync" disabled={busy} onClick={() => load()}>Reload</Button><a className="btn" href="#/connect">All connections</a></div>
      </div>
      {error && <Note tone="bad">{error}</Note>}
      {got && <Note tone="ok">Your browser is downloading {got}.</Note>}
      <Card title={here.at(-1) ?? 'Shares'} side={list ? `${list.entries.length}${list.more ? '+' : ''} ${list.entries.length === 1 ? 'item' : 'items'}` : ''} className="flush">
        <div className="pad">
          <nav className="conn-crumbs" aria-label="Folder">
            <a href={to([])} aria-current={here.length ? undefined : 'location'}>Shares</a>
            {here.map((x, i) => <a key={i} href={to(here.slice(0, i + 1))} aria-current={i === here.length - 1 ? 'location' : undefined}>{x}</a>)}
          </nav>
          {list && list.entries.length > 20 && <div className="field"><input type="search" aria-label="Filter this folder" placeholder="Filter this folder" value={filter} onChange={e => setFilter(e.target.value)} /></div>}
          {list?.more && <Note tone="warn">This folder is too big to show whole. These are only its first {list.entries.length} items.</Note>}
          {!list && busy && <p>Loading…</p>}
          {list && shown.length === 0 && <p className="m">{list.entries.length ? 'Nothing matches that.' : share ? 'This folder is empty.' : 'This user sees no shares.'}</p>}
        </div>
        {shown.length > 0 && (
          <table>
            <thead><tr><th>Name</th>{share && <><th className="r">Size</th><th className="hide">Changed</th><th /></>}</tr></thead>
            <tbody>{shown.map(e => (
              <tr key={e.name}>
                <td><span className="conn-name"><Icon name={e.folder ? folder : paper} />{e.folder ? <a href={to([...here, e.name])}>{e.name}</a> : e.name}</span></td>
                {share && <>
                  <td className="r num nowrap">{e.folder ? '' : bytes(e.size)}</td>
                  <td className="hide nowrap">{e.modified > 0 ? when(e.modified) : ''}</td>
                  <td className="r">{!e.folder && <div className="acts"><Button icon={{ path: 'M12 4v11M6 10l6 6 6-6M5 20h14' }} disabled={busy} title="Download" aria-label={'Download ' + e.name} onClick={() => download(e.name)}><span>Download</span></Button></div>}</td>
                </>}
              </tr>
            ))}</tbody>
          </table>
        )}
      </Card>
    </>
  )
}
