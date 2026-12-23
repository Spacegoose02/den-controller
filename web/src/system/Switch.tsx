import { useState, type FormEvent } from 'react'
import type { System } from '../api'
import type { Section } from '../extend'
import { LastTrial, OpenTrial, useTrial, type Trial } from '../Trial'
import { Button, Card, Dialog, Field, Note, Tag } from '../ui'
import './Switch.css'

type Port = { name: string; untagged: number; tagged: number[]; odd: boolean; up: boolean; carrier: boolean }
type Bridge = { name: string; ports: Port[]; vlans: { id: number; used: string[] }[]; used: string[]; live: boolean }
type View = Trial & { bridges: Bridge[]; notes: string[] }
type Change = { bridge: string } & (
  { do: 'start' } | { do: 'add' | 'remove'; vlan: number } | { do: 'port'; port: string; untagged: number; tagged: number[] })
type Ask = { change: Change; title: string; text: string; button: string }

export const section: Section = { order: 35, shows: s => s.control && s.kind === 'openwrt', Component: Switch }

const names = (l: string[]) => l.join(', ')
const label = (v: { id: number; used: string[] }) => v.used.length ? `${v.id} (${names(v.used)})` : `${v.id}`

function Switch({ s }: { s: System }) {
  const { v, ends, doing, busy, error, clear, quiet, open, send: post, settle } = useTrial<View, Change>(s, 'switch')
  const [ask, setAsk] = useState<Ask>()
  const [edit, setEdit] = useState<{ b: Bridge; p: Port }>()
  const send = async (change: Change) => {
    const ok = await post(change)
    if (ok) { setAsk(undefined); setEdit(undefined) }
    return ok
  }

  if (!v) {
    return (
      <Card title="Switch ports and VLANs">
        <p>Choose which VLANs each port is in. This opens with your vault passphrase.</p>
        {error && <Note tone="bad">{error}</Note>}
        <Button look="main" icon="key" disabled={busy} onClick={open}>{busy ? 'Opening…' : 'Open'}</Button>
      </Card>
    )
  }
  const locked = busy || !!v.open || !v.ready
  const start = (a: Ask) => { clear(); setAsk(a) }
  return (
    <>
      {error && !ask && !edit && <Note tone="bad">{error}</Note>}
      {v.open && <OpenTrial key={v.open.id} open={v.open} ends={ends} busy={busy} doing={doing} settle={settle} look={quiet} word="device" where="LuCI or on the command line" all="all of the device's network settings" />}
      <LastTrial v={v} word="device" />
      {!v.ready && <Note tone="bad">The undo helper on the device isn&apos;t ready, so nothing can be changed. Paste its commands again: they are under Controls.</Note>}
      <Card title="Changes" side={<Button icon="sync" disabled={busy} onClick={open}>Look again</Button>}>
        <p>After each change you have 90 seconds to check that everything still works. If you don&apos;t keep the change, the device takes it back by itself.</p>
        {v.notes.length > 0 && <ul className="notes m">{v.notes.map(n => <li key={n}>{n}</li>)}</ul>}
      </Card>
      {v.bridges.map(b => b.vlans.length === 0
        ? <Card key={b.name} title={`Switch ports on ${b.name}`} side="No VLANs">
          <p>{b.ports.length ? `${names(b.ports.map(p => p.name))} all belong to one network.` : 'This bridge has no ports.'} With VLANs you can divide them, for example to keep cameras or guests apart.</p>
          {b.ports.length > 0 && <Button look="main" icon="plus" disabled={locked} onClick={() => start({
            title: `Set up VLANs on ${b.name}?`, button: 'Set up VLANs', change: { do: 'start', bridge: b.name },
            text: `Every port and ${b.used.length ? `the network ${names(b.used)}` : 'everything on it'} moves to VLAN 1, so all of them can still reach each other. Your devices may lose the network for some seconds.`,
          })}>Set up VLANs</Button>}
        </Card>
        : <Ports key={b.name} b={b} locked={locked} edit={p => { clear(); setEdit({ b, p }) }} ask={start} send={send} />)}
      {edit && <EditPort {...edit} busy={busy} doing={doing} error={error} send={send} close={() => setEdit(undefined)} />}
      {ask && (
        <Dialog title={ask.title} onClose={() => setAsk(undefined)}>
          <p>{ask.text} The device takes this back after 90 seconds, unless you keep it.</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="danger" disabled={busy} onClick={() => send(ask.change)}>{doing || ask.button}</Button><Button onClick={() => setAsk(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
    </>
  )
}

const carries = (p: Port) => [p.untagged ? `VLAN ${p.untagged} untagged` : '', p.tagged.length ? `VLAN ${p.tagged.join(', ')} tagged` : ''].filter(Boolean).join(', ') || 'No VLAN, so nothing gets through'

function Ports({ b, locked, edit, ask, send }: { b: Bridge; locked: boolean; edit: (p: Port) => void; ask: (a: Ask) => void; send: (c: Change) => Promise<boolean> }) {
  const [id, setId] = useState('')
  const add = async (e: FormEvent) => {
    e.preventDefault()
    if (!locked && await send({ do: 'add', bridge: b.name, vlan: Number(id) })) setId('')
  }
  const on = (id: number) => b.ports.filter(p => p.untagged === id || p.tagged.includes(id)).map(p => p.name)
  return (
    <>
      <Card title={`Switch ports on ${b.name}`} side={`${b.ports.filter(p => p.carrier).length} of ${b.ports.length} connected`} className="flush">
        <table>
          <thead><tr><th>Port</th><th className="hide">State</th><th>VLANs</th><th className="r">Actions</th></tr></thead>
          <tbody>{b.ports.map(p => (
            <tr key={p.name}>
              <td className="switch-act"><b>{p.name}</b></td>
              <td className="hide">{p.carrier ? <Tag tone="ok">Connected</Tag> : <Tag tone="idle" icon="stopped">{p.up ? 'Nothing connected' : 'Turned off'}</Tag>}</td>
              <td>{carries(p)}</td>
              <td className="r switch-act">{p.odd ? <span className="m">Only in LuCI</span> : <Button disabled={locked} aria-label={`Change ${p.name}`} onClick={() => edit(p)}>Change</Button>}</td>
            </tr>
          ))}</tbody>
        </table>
      </Card>
      <Card title={`VLANs on ${b.name}`} side={String(b.vlans.length)} className="flush">
        <table>
          <thead><tr><th>VLAN</th><th>Ports</th><th className="r">Actions</th></tr></thead>
          <tbody>{b.vlans.map(v => (
            <tr key={v.id}>
              <td><b>{v.id}</b>{v.used.length > 0 && <span className="m switch-used">Network {names(v.used)}</span>}</td>
              <td>{names(on(v.id)) || <span className="m">None yet</span>}</td>
              <td className="r switch-act">{v.used.length > 0 || b.vlans.length === 1 ? <span className="m">In use</span> : <Button disabled={locked} aria-label={`Remove VLAN ${v.id}`} onClick={() => ask({
                title: `Remove VLAN ${v.id}?`, button: 'Remove', change: { do: 'remove', bridge: b.name, vlan: v.id },
                text: on(v.id).length ? `${names(on(v.id))} will no longer carry it.` : 'No port uses it.',
              })}>Remove</Button>}</td>
            </tr>
          ))}</tbody>
        </table>
        <form className="switch-add pad" onSubmit={add}>
          <Field label="New VLAN" type="number" min={1} max={4094} value={id} onChange={e => setId(e.target.value)} placeholder="20" required />
          <Button type="submit" look="main" icon="plus" disabled={locked}>Add</Button>
        </form>
      </Card>
    </>
  )
}

function EditPort({ b, p, busy, doing, error, send, close }: { b: Bridge; p: Port; busy: boolean; doing: string; error: string; send: (c: Change) => Promise<boolean>; close: () => void }) {
  const [untagged, setUntagged] = useState(p.untagged)
  const [tagged, setTagged] = useState(p.tagged)
  const keep = tagged.filter(t => t !== untagged)
  const same = untagged === p.untagged && [...keep].sort().join() === [...p.tagged].sort().join()
  return (
    <Dialog title={`VLANs on ${p.name}`} onClose={close}>
      <div className="field"><label htmlFor="switch-untagged">Untagged VLAN</label>
        <select id="switch-untagged" value={untagged} onChange={e => setUntagged(Number(e.target.value))}>
          <option value={0}>None</option>
          {b.vlans.map(v => <option key={v.id} value={v.id}>{label(v)}</option>)}
        </select>
        <small>For a computer, a camera or anything else that knows nothing about VLANs</small>
      </div>
      <fieldset className="switch-tagged">
        <legend>Tagged VLANs</legend>
        {b.vlans.map(v => <label key={v.id} className="check"><input type="checkbox" disabled={v.id === untagged} checked={keep.includes(v.id)} onChange={e => setTagged(e.target.checked ? [...keep, v.id] : keep.filter(t => t !== v.id))} />{label(v)}</label>)}
        <small className="m">For another switch, an access point or a router that is set up for the same VLANs</small>
      </fieldset>
      <p>If Den Controller or your internet connection is behind {p.name}, a wrong choice cuts it off. The device takes the change back after 90 seconds, unless you keep it.</p>
      {error && <Note tone="bad">{error}</Note>}
      <div className="row"><Button look="danger" disabled={busy || same} onClick={() => send({ do: 'port', bridge: b.name, port: p.name, untagged, tagged: keep })}>{doing || 'Change port'}</Button><Button onClick={close}>Cancel</Button></div>
    </Dialog>
  )
}
