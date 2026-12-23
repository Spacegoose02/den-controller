import { useState, type FormEvent } from 'react'
import { Button, Card, Dialog, Field, Note, Tag } from './ui'

export type Network = { id: string; name: string; device: string; parent?: string; tag?: number; on: boolean; address: string; fixed?: string; locked?: boolean }
export type NetworkChange =
  | { do: 'add-network'; parent: string; tag: number; name: string; address: string }
  | { do: 'address'; network: string; address: string }
  | { do: 'on' | 'off' | 'remove-network'; network: string }
type Ask = { change: NetworkChange; title: string; text: string; button: string }

const place = (n: Network) => n.tag ? `VLAN ${n.tag} on ${n.parent}` : n.device

/** A firewall's interfaces and VLANs. `ask` asks before it makes a change, and `send` makes it at once. */
export function Networks({ list, parents, locked, busy, doing, error, clear, send, ask }: {
  list: Network[]; parents: string[]; locked: boolean; busy: boolean; doing: string; error: string
  clear: () => void; send: (c: NetworkChange) => Promise<boolean>; ask: (a: Ask) => void
}) {
  const [edit, setEdit] = useState<Network>()
  const [add, setAdd] = useState(false)
  const close = () => { setEdit(undefined); setAdd(false) }
  const then = (a: Ask) => { close(); ask(a) }
  return (
    <Card title="Interfaces and VLANs" side={`${list.filter(n => n.on).length} of ${list.length} on`} className="flush">
      <div className="pad">
        <p>These are the firewall&apos;s interfaces. With a VLAN you can add a separate network, for example for guests or cameras, over a cable that is already there.</p>
        {error && !edit && !add && <Note tone="bad">{error}</Note>}
      </div>
      <table>
        <thead><tr><th>Network</th><th>State</th><th className="r">Actions</th></tr></thead>
        <tbody>{list.map(n => (
          <tr key={n.id}>
            <td><b className="fw-name">{n.name}</b><span className="m fw-what">{place(n)}, {n.fixed ?? (n.address || 'no address')}</span></td>
            <td>{n.on ? <Tag tone="ok">On</Tag> : <Tag tone="idle">Off</Tag>}</td>
            <td className="r fw-flip">{n.fixed ? <span className="m">Only in OPNsense</span> : <Button disabled={locked} aria-label={`Change ${n.name}`} onClick={() => { clear(); setEdit(n) }}>Change</Button>}</td>
          </tr>
        ))}</tbody>
      </table>
      {parents.length > 0 && <div className="pad row"><Button look="main" icon="plus" disabled={locked} onClick={() => { clear(); setAdd(true) }}>Add a VLAN</Button></div>}
      {edit && <Edit n={edit} busy={busy} doing={doing} error={error} send={send} ask={then} close={close} />}
      {add && <Add list={list} parents={parents} busy={busy} doing={doing} error={error} send={send} close={close} />}
    </Card>
  )
}

function Edit({ n, busy, doing, error, send, ask, close }: { n: Network; busy: boolean; doing: string; error: string; send: (c: NetworkChange) => Promise<boolean>; ask: (a: Ask) => void; close: () => void }) {
  const [address, setAddress] = useState(n.address)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (await send({ do: 'address', network: n.id, address })) close()
  }
  return (
    <Dialog title={`Change ${n.name}`} onClose={close}>
      <form onSubmit={submit}>
        <Field label="The firewall's address" value={address} onChange={e => setAddress(e.target.value)} placeholder="192.168.30.1/24" autoCapitalize="none" spellCheck={false} required
          help="With the size of the network after the slash" />
        <p>Devices on {n.name} use this address to get out. DHCP ranges don&apos;t move along, so change those in OPNsense too. The firewall takes this back after 90 seconds, unless you keep it.</p>
        {error && <Note tone="bad">{error}</Note>}
        <div className="row"><Button type="submit" look="danger" disabled={busy || address.trim() === n.address}>{doing || 'Change address'}</Button><Button onClick={close}>Cancel</Button></div>
      </form>
      <div className="row">
        <Button disabled={busy} onClick={() => ask({
          title: `Turn ${n.on ? 'off' : 'on'} ${n.name}?`, button: n.on ? 'Turn off' : 'Turn on', change: { do: n.on ? 'off' : 'on', network: n.id },
          text: n.on ? `Everything on ${n.name} loses the firewall, and with it the internet and your other networks.` : `The firewall is reachable again at ${n.address || 'this network'}, as far as your rules allow.`,
        })}>{n.on ? 'Turn off…' : 'Turn on…'}</Button>
        {!!n.tag && !n.locked && <Button disabled={busy} onClick={() => ask({
          title: `Remove ${n.name}?`, button: 'Remove', change: { do: 'remove-network', network: n.id },
          text: `This removes ${place(n)} from the firewall, and with it every rule that is only for this network. Its DHCP settings stay in OPNsense.`,
        })}>Remove…</Button>}
      </div>
      {!!n.tag && n.locked && <p className="m">It is locked in OPNsense, so it can&apos;t be removed from here.</p>}
    </Dialog>
  )
}

function Add({ list, parents, busy, doing, error, send, close }: { list: Network[]; parents: string[]; busy: boolean; doing: string; error: string; send: (c: NetworkChange) => Promise<boolean>; close: () => void }) {
  const on = (p: string) => list.filter(n => n.device === p).map(n => n.name).join(', ')
  const [parent, setParent] = useState(parents.find(p => on(p) === 'LAN') ?? parents[0])
  const [tag, setTag] = useState('')
  const [name, setName] = useState('')
  const [address, setAddress] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (await send({ do: 'add-network', parent, tag: Number(tag), name, address })) close()
  }
  return (
    <Dialog title="Add a VLAN" onClose={close}>
      <form onSubmit={submit}>
        <Field label="Name" value={name} onChange={e => setName(e.target.value)} placeholder="guests" maxLength={30} pattern="[A-Za-z0-9_]+" title="Letters, numbers and underscores" autoCapitalize="none" spellCheck={false} required />
        <Field label="VLAN number" type="number" min={1} max={4094} value={tag} onChange={e => setTag(e.target.value)} placeholder="30" required help="The same as on your switches and access points" />
        <div className="field"><label htmlFor="networks-parent">Port</label>
          <select id="networks-parent" value={parent} onChange={e => setParent(e.target.value)}>
            {parents.map(p => <option key={p} value={p}>{on(p) ? `${p} (${on(p)})` : p}</option>)}
          </select>
          <small>The firewall&apos;s port that carries it</small>
        </div>
        <Field label="The firewall's address" value={address} onChange={e => setAddress(e.target.value)} placeholder="192.168.30.1/24" autoCapitalize="none" spellCheck={false} required
          help="With the size of the network after the slash" />
        <p>The new network starts closed: nothing on it gets out until you add rules in OPNsense, and devices get no address until you set up DHCP there. The firewall takes this back after 90 seconds, unless you keep it.</p>
        {error && <Note tone="bad">{error}</Note>}
        <div className="row"><Button type="submit" look="main" disabled={busy}>{doing || 'Add'}</Button><Button onClick={close}>Cancel</Button></div>
      </form>
    </Dialog>
  )
}
