import type { Link, System } from '../api'
import type { Section } from '../extend'
import { bytes, Card, Tag } from '../ui'
import './Links.css'

const kinds: Record<Link['kind'], { title: string; up: string; down: string }> = {
  wan: { title: 'Internet', up: 'Online', down: 'Not connected' },
  device: { title: 'Network devices', up: 'Connected', down: 'Not connected' },
  network: { title: 'Networks', up: 'Up', down: 'Down' },
  port: { title: 'Ports', up: 'Connected', down: 'Nothing connected' },
  wifi: { title: 'Wi-Fi', up: 'On', down: 'Off' },
}

function LinkTag({ l }: { l: Link }) {
  const k = kinds[l.kind]
  return l.state === 'up' ? <Tag tone="ok">{k.up}</Tag>
    : l.state === 'bad' ? <Tag tone="bad">Offline</Tag>
      : l.state === 'warn' ? <Tag tone="warn">Warning</Tag>
        : <Tag tone="idle" icon="stopped">{l.state === 'off' ? 'Turned off' : k.down}</Tag>
}

const amount = (n: number) => n < 0 ? '' : bytes(n)

function Links({ s }: { s: System }) {
  return Object.entries(kinds).map(([kind, k]) => {
    const list = (s.status.data?.links ?? []).filter(l => l.kind === kind)
    if (!list.length) return null
    const on = list.some(l => l.node)
    const traffic = list.some(l => l.in >= 0 || l.out >= 0)
    return (
      <Card key={kind} title={k.title} side={`${list.filter(l => l.state === 'up').length} of ${list.length} ${k.up.toLowerCase()}`} className="flush">
        <table>
          <thead><tr>
            <th>Name</th>{on && <th className="hide">{kind === 'device' ? 'Site' : 'Device'}</th>}<th>State</th><th className="hide">Details</th>
            {traffic && <><th className="r hide">Received</th><th className="r hide">Sent</th></>}
          </tr></thead>
          <tbody>{list.map((l, i) => (
            <tr key={i}>
              <td><b>{l.name}</b>{l.detail && <div className="m links-small">{l.detail}</div>}</td>
              {on && <td className="hide">{l.node}</td>}
              <td><LinkTag l={l} /></td>
              <td className="hide m">{l.detail}</td>
              {traffic && <><td className="r num hide">{amount(l.in)}</td><td className="r num hide">{amount(l.out)}</td></>}
            </tr>
          ))}</tbody>
        </table>
      </Card>
    )
  })
}

export const section: Section = { order: 5, shows: s => !!s.status.data?.links?.length, Component: Links }
