import { useEffect, useState } from 'react'
import { api, type System } from '../api'
import type { Section } from '../extend'
import { ago, Button, Card, Dialog, Field, Note, Tag, useAction } from '../ui'
import './Devices.css'

type Device = { id: string; name: string; ip?: string; network?: string; site?: string; online: boolean; seen?: number; blocked: boolean; fixed?: string }

export const section: Section = { order: 40, shows: s => s.control && s.kind === 'omada', Component: Devices }

const shown = 20
const text = (d: Device) => [d.name, d.ip, d.network, d.site].join(' ').toLowerCase()

function Devices({ s }: { s: System }) {
  const [list, setList] = useState<Device[]>()
  const [find, setFind] = useState('')
  const [ask, setAsk] = useState<Device>()
  const { busy, error, run, clear } = useAction()
  const at = `/systems/${s.id}/devices`
  const [first, setFirst] = useState('') // why the first look failed
  useEffect(() => { api<Device[]>('GET', at).then(setList, (e: Error) => setFirst(e.message)) }, [at])
  const look = () => { setFirst(''); return run(async () => setList(await api<Device[]>('GET', at))) }
  const set = async (d: Device, blocked: boolean) => {
    if (await run(async () => setList(await api<Device[]>('POST', at, { id: d.id, blocked })))) setAsk(undefined)
  }

  const words = find.trim().toLowerCase()
  const found = list?.filter(d => text(d).includes(words)) ?? []
  return (
    <>
      <Card title="Wi-Fi devices" side={<Button icon="sync" disabled={busy} onClick={look}>Look again</Button>} className="flush">
        <div className="pad">
          <p>A blocked device can&apos;t use your network until you unblock it. The list shows who is on your Wi-Fi, and who was in the last 30 days.</p>
          {(error || first) && !ask && <Note tone="bad">{error || first}</Note>}
          {!list && !error && !first && <p className="m">Loading…</p>}
          {list && list.length > 10 && <Field label="Find" type="search" value={find} onChange={e => setFind(e.target.value)} />}
          {list && found.length === 0 && <p className="m">{list.length ? 'Nothing matches.' : 'No Wi-Fi devices yet.'}</p>}
        </div>
        {found.length > 0 && (
          <table>
            <thead><tr><th>Device</th><th>State</th><th className="r">Actions</th></tr></thead>
            <tbody>{found.slice(0, shown).map(d => (
              <tr key={d.id}>
                <td><b>{d.name}</b><br /><span className="m">{[d.ip, d.network, d.site, !d.online && d.seen && 'seen ' + ago(d.seen)].filter(Boolean).join(' · ')}</span></td>
                <td>{d.blocked ? <Tag tone="bad">Blocked</Tag> : d.online ? <Tag tone="ok">Connected</Tag> : <Tag tone="idle" icon="stopped">Away</Tag>}</td>
                <td className="r devices-act">{d.blocked
                  ? <Button disabled={busy} aria-label={`Unblock ${d.name}`} onClick={() => set(d, false)}>Unblock</Button>
                  : d.fixed ? <span className="m">{d.fixed}</span>
                    : <Button disabled={busy} aria-label={`Block ${d.name}`} onClick={() => { clear(); setAsk(d) }}>Block</Button>}</td>
              </tr>
            ))}</tbody>
          </table>
        )}
        {found.length > shown && <p className="pad m">Showing {shown} of {found.length}. Use Find to see the others.</p>}
      </Card>
      {ask && (
        <Dialog title={`Block ${ask.name}?`} onClose={() => setAsk(undefined)}>
          <p>It loses your network until you unblock it here or in Omada. Don&apos;t block the device you are using now, or a server that Den Controller needs.</p>
          <p className="m">Phones can hide behind a private Wi-Fi address. One that changes its address comes back as a new device.</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="danger" disabled={busy} onClick={() => set(ask, true)}>{busy ? 'Blocking…' : 'Block'}</Button><Button onClick={() => setAsk(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
    </>
  )
}
