import { useState, type FormEvent } from 'react'
import type { System } from '../api'
import type { Section } from '../extend'
import { Networks, type Network, type NetworkChange } from '../Networks'
import { LastTrial, OpenTrial, useTrial, type Trial } from '../Trial'
import { Button, Card, Dialog, Field, Note, Tag } from '../ui'
import './Firewall.css'

type List = { id: string; name: string; about: string; off?: boolean; nets: boolean; items: string[] }
type Rule = { id: string; on: boolean; action: string; where: string; name: string; what: string }
type View = Trial & { lists: List[]; rules: Rule[] | null; forwards: Rule[] | null; networks: Network[] | null; parents: string[] | null; notes: string[] }
type Change = { do: 'add' | 'remove'; list: string; address: string } | { do: 'on' | 'off'; rule: string } | { do: 'on' | 'off'; forward: string } | NetworkChange

export const section: Section = { order: 35, shows: s => s.control && s.kind === 'opnsense', Component: Firewall }

const shown = 40

function Firewall({ s }: { s: System }) {
  const { v, ends, doing, busy, error, clear, quiet, open, send: post, settle } = useTrial<View, Change>(s, 'firewall')
  const [ask, setAsk] = useState<{ change: Change; title: string; text: string; button: string }>()
  const [last, setLast] = useState('') // the list of the last attempt, which shows its error
  const send = async (change: Change) => {
    setLast('list' in change ? change.list : 'rule' in change ? 'rules' : 'forward' in change ? 'forwards' : 'networks')
    const ok = await post(change)
    if (ok) setAsk(undefined)
    return ok
  }

  if (!v) {
    return (
      <Card title="Rules, address lists and VLANs">
        <p>Turn rules and port forwards on and off, change the address lists that they use, and add or change interfaces and VLANs. This opens with your vault passphrase.</p>
        {error && <Note tone="bad">{error}</Note>}
        <Button look="main" icon="key" disabled={busy} onClick={() => { setLast(''); void open() }}>{busy ? 'Opening…' : 'Open'}</Button>
      </Card>
    )
  }
  const locked = busy || !!v.open || !v.ready
  return (
    <>
      {error && !ask && !last && <Note tone="bad">{error}</Note>}
      {v.open && <OpenTrial key={v.open.id} open={v.open} ends={ends} busy={busy} doing={doing} settle={x => { setLast(''); void settle(x) }} look={quiet} word="firewall" where="OPNsense" all="all of the firewall's settings" />}
      <LastTrial v={v} word="firewall" />
      {!v.ready && <Note tone="bad">The undo helper on the firewall isn&apos;t ready, so nothing can be changed. Paste its commands again: they are under Controls.</Note>}
      <Card title="Changes" side={<Button icon="sync" disabled={busy} onClick={() => { setLast(''); void open() }}>Look again</Button>}>
        <p>After each change you have 90 seconds to check that everything still works. If you don&apos;t keep the change, the firewall takes it back by itself.</p>
        {v.notes.length > 0 && <ul className="notes m">{v.notes.map(n => <li key={n}>{n}</li>)}</ul>}
        {v.lists.length === 0 && <p className="m">There are no lists of hosts or networks yet. Make one in OPNsense under Firewall → Aliases, and use it in a rule. OPNsense goes by the first rule that fits, so a rule that blocks belongs above the ones that allow.</p>}
      </Card>
      {v.rules && (
        <Rules title="Rules" about="These are the rules you made. The firewall goes by the first one that fits." none="You have no rules of your own yet. Make them in OPNsense under Firewall → Rules."
          rules={v.rules} locked={locked} doing={last === 'rules' && !ask ? doing : ''} error={last === 'rules' && !ask ? error : ''}
          flip={r => {
            clear()
            setAsk({
              title: `Turn ${r.on ? 'off' : 'on'} “${r.name}”?`,
              text: `This rule ${r.action === 'pass' ? 'allows' : 'blocks'} ${r.what}, on ${r.where}. ${r.on ? 'Without it, the rules below it decide.' : 'It counts before the rules below it.'}`,
              button: r.on ? 'Turn off' : 'Turn on', change: { do: r.on ? 'off' : 'on', rule: r.id },
            })
          }} />
      )}
      {v.forwards && (
        <Rules title="Port forwards" about="These let the internet reach something on your network." none="You have no port forwards. Make them in OPNsense under Firewall → NAT → Destination NAT."
          rules={v.forwards} locked={locked} doing={last === 'forwards' && !ask ? doing : ''} error={last === 'forwards' && !ask ? error : ''}
          flip={r => {
            clear()
            setAsk({
              title: `Turn ${r.on ? 'off' : 'on'} “${r.name}”?`,
              text: r.action === 'except' ? `This is an exception from your other port forwards: ${r.what}, on ${r.where}.`
                : `It forwards ${r.what}, on ${r.where}. ${r.on ? 'Without it, nobody new can reach that through this port. Connections that are already open can go on.' : 'Anyone who can reach that address can then use it, unless a rule keeps them out.'}`,
              button: r.on ? 'Turn off' : 'Turn on', change: { do: r.on ? 'off' : 'on', forward: r.id },
            })
          }} />
      )}
      {v.networks && (
        <Networks list={v.networks} parents={v.parents ?? []} locked={locked} busy={busy} doing={last === 'networks' ? doing : ''} error={last === 'networks' && !ask ? error : ''}
          clear={clear} send={send} ask={a => { clear(); setAsk(a) }} />
      )}
      {v.lists.map(l => (
        <OneList key={l.id} l={l} locked={locked} doing={last === l.id ? doing : ''} error={last === l.id && !ask ? error : ''} send={send}
          remove={address => {
            clear()
            setAsk({
              title: `Remove ${address}?`, button: 'Remove', change: { do: 'remove', list: l.id, address },
              text: `Rules that use ${l.name} no longer apply to ${address}.${l.items.length === 1 ? ' The list is empty after this.' : ''}`,
            })
          }} />
      ))}
      {ask && (
        <Dialog title={ask.title} onClose={() => setAsk(undefined)}>
          <p>{ask.text} The firewall takes this back after 90 seconds, unless you keep it.</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="danger" disabled={busy} onClick={() => send(ask.change)}>{doing || ask.button}</Button><Button onClick={() => setAsk(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
    </>
  )
}

const verbs: Record<string, string> = { pass: 'Allows', block: 'Blocks', reject: 'Refuses', forward: 'Forwards', except: "Doesn't forward" }

function Rules({ title, about, none, rules, locked, doing, error, flip }: { title: string; about: string; none: string; rules: Rule[]; locked: boolean; doing: string; error: string; flip: (r: Rule) => void }) {
  const [find, setFind] = useState('')
  const [all, setAll] = useState(false)
  const words = find.trim().toLowerCase()
  const list = rules.filter(r => `${r.name} ${r.what} ${r.where} ${r.action}`.toLowerCase().includes(words))
  return (
    <Card title={title} side={`${rules.filter(r => r.on).length} of ${rules.length} on`} className="flush">
      <div className="pad">
        <p>{about}</p>
        {rules.length > 10 && <Field label="Find" type="search" value={find} onChange={e => setFind(e.target.value)} />}
        {list.length === 0 && <p className="m">{rules.length ? 'Nothing matches.' : none}</p>}
        {error && <Note tone="bad">{error}</Note>}
        {doing && <p className="m" role="status">{doing}</p>}
      </div>
      {list.length > 0 && (
        <table>
          <thead><tr><th>{title === 'Rules' ? 'Rule' : 'Port forward'}</th><th>State</th><th className="r">Actions</th></tr></thead>
          <tbody>{list.slice(0, all ? undefined : shown).map(r => (
            <tr key={r.id}>
              <td><b className="fw-name">{r.name}</b><span className="m fw-what">{verbs[r.action] ?? r.action} {r.name === r.what ? 'this' : r.what} on {r.where}</span></td>
              <td>{r.on ? <Tag tone="ok">On</Tag> : <Tag tone="idle">Off</Tag>}</td>
              <td className="r fw-flip"><Button disabled={locked} aria-label={`Turn ${r.on ? 'off' : 'on'} ${r.name}`} onClick={() => flip(r)}>{r.on ? 'Turn off' : 'Turn on'}</Button></td>
            </tr>
          ))}</tbody>
        </table>
      )}
      {!all && list.length > shown && <div className="pad row"><Button onClick={() => setAll(true)}>Show all {list.length}</Button></div>}
    </Card>
  )
}

function OneList({ l, locked, doing, error, send, remove }: { l: List; locked: boolean; doing: string; error: string; send: (c: Change) => Promise<boolean>; remove: (address: string) => void }) {
  const [address, setAddress] = useState('')
  const [find, setFind] = useState('')
  const items = l.items.filter(i => i.toLowerCase().includes(find.trim().toLowerCase()))
  const add = async (e: FormEvent) => {
    e.preventDefault()
    if (!locked && await send({ do: 'add', list: l.id, address })) setAddress('')
  }
  return (
    <Card title={l.name} side={l.off ? <Tag tone="idle">Switched off</Tag> : String(l.items.length)}>
      {l.about && <p>{l.about}</p>}
      {l.items.length > 10 && <Field label="Find" type="search" value={find} onChange={e => setFind(e.target.value)} />}
      {items.length > 0
        ? <ul className="fw-items">{items.slice(0, shown).map(i => <li key={i}><span className="num">{i}</span><Button disabled={locked} aria-label={`Remove ${i} from ${l.name}`} onClick={() => remove(i)}>Remove</Button></li>)}</ul>
        : <p className="m">{l.items.length ? 'Nothing matches.' : 'This list is empty.'}</p>}
      {items.length > shown && <p className="m">Showing {shown} of {items.length}. Use Find to see the others.</p>}
      <form className="fw-add" onSubmit={add}>
        <Field label={l.nets ? 'Address or network' : 'Address'} value={address} onChange={e => setAddress(e.target.value)} placeholder={l.nets ? '192.0.2.0/24' : '192.0.2.7'} autoCapitalize="none" spellCheck={false} required />
        <Button type="submit" look="main" icon="plus" disabled={locked}>Add</Button>
      </form>
      {error && <Note tone="bad">{error}</Note>}
      {doing && <p className="m" role="status">{doing}</p>}
    </Card>
  )
}
