import type { System } from '../api'
import type { BoardCard } from '../extend'

const disks = (list: System[]) => list.filter(s => !['down', 'auth', 'cert'].includes(s.status.state))
  .flatMap(s => (s.status.data?.stores ?? []).filter(x => x.temp > 0).map(x => ({ s, x }))).sort((a, b) => b.x.temp - a.x.temp)

export const card: BoardCard = {
  id: 'hottest', name: 'Hottest disk', order: 20, w: 3, h: 2, start: true, shows: list => disks(list).length > 0,
  Component: ({ list }) => {
    const [first, ...rest] = disks(list)
    return first && <>
      <p className="tile-big"><b className="num">{first.x.temp} °C</b> <span className="m">{first.x.name}</span></p>
      <p><a href={'#//system/' + first.s.id}>{first.s.name}</a></p>
      <ul className="tile-list">{rest.slice(0, 12).map(({ s, x }) => <li key={s.id + x.node + x.name}><span className="cut">{x.name} <span className="m">{s.name}</span></span><span className="num">{x.temp} °C</span></li>)}</ul>
    </>
  },
}
