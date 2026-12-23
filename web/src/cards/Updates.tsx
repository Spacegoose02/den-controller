import type { BoardCard } from '../extend'
import { Tag } from '../ui'

export const card: BoardCard = {
  id: 'updates', name: 'Updates', order: 10, w: 3, h: 2, start: true,
  Component: ({ list }) => {
    const n = list.reduce((a, s) => a + s.updates, 0), on = list.filter(s => s.updates > 0).length
    return <>
      <p className="tile-big"><b className="num">{n}</b> <span className="m">{n ? `waiting on ${on === 1 ? '1 system' : on + ' systems'}` : 'waiting'}</span></p>
      <div className="tile-foot">{n ? <a href="#/updates"><Tag tone="info" icon="up">Review them</Tag></a> : <Tag tone="ok">Nothing found</Tag>}</div>
    </>
  },
}
