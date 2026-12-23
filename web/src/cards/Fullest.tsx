import type { System } from '../api'
import type { BoardCard } from '../extend'
import { Meter } from '../ui'

const stores = (list: System[]) => list.filter(s => !['down', 'auth', 'cert'].includes(s.status.state))
  .flatMap(s => (s.status.data?.stores ?? []).filter(x => x.total > 0).map(x => ({ s, x, used: x.used / x.total * 100 }))).sort((a, b) => b.used - a.used)

export const card: BoardCard = {
  id: 'fullest', name: 'Fullest storage', order: 30, w: 4, h: 3, start: false, shows: list => stores(list).length > 0,
  Component: ({ list }) => <>{stores(list).slice(0, 12).map(({ s, x, used }) => <Meter key={s.id + x.node + x.kind + x.name} label={`${x.name} on ${s.name}`} value={used} />)}</>,
}
