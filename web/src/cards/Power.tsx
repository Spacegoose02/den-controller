import type { System } from '../api'
import type { BoardCard } from '../extend'
import { Meter, Tag, uptime } from '../ui'

const all = (list: System[]) => list.flatMap(s => (s.status.data?.ups ?? []).map(u => ({ s, u })))

export const card: BoardCard = {
  id: 'power', name: 'Battery backup', order: 40, w: 3, h: 2, start: true, shows: list => all(list).length > 0,
  Component: ({ list }) => <>{all(list).map(({ s, u }) => {
    const old = ['down', 'auth', 'cert'].includes(s.status.state)
    return (
      <div key={s.id + u.id} className="tile-ups">
        <div className="lr wrap"><b>{u.name}</b>{old ? <Tag tone="warn">Not known now</Tag> : u.state === 'online' ? <Tag tone="ok">On mains power</Tag> : u.state === 'battery' || u.state === 'low' ? <Tag tone="bad">On battery</Tag> : <Tag tone="warn">{u.state === 'off' ? 'Switched off' : 'Unknown'}</Tag>}</div>
        {!old && <Meter label={u.runtime > 0 ? `Battery, ${uptime(u.runtime)} left` : 'Battery'} value={u.charge} level={u.charge >= 0 && u.charge < 25 ? 'full' : ''} />}
      </div>
    )
  })}</>,
}
