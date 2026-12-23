import type { Guest, Node, System } from '../api'
import { useLoad, type History, type Point } from '../health'
import { ago, Meter, StateTag, Tag } from '../ui'

const pct = (v: number) => (v < 0 ? '–' : Math.round(v) + '%')

const nouns: Record<string, string> = { container: 'containers', app: 'apps', vm: 'machines', lxc: 'machines', game: 'game servers' }
/** The one figure that says most about a system, with the words after it. */
function headline(s: System): [string, string] | undefined {
  const d = s.status.data
  if (!d) return
  const g = (d.guests ?? []).filter((x: Guest) => nouns[x.kind])
  if (g.length) {
    const n = [...new Set(g.map(x => nouns[x.kind]))]
    return [String(g.filter(x => x.state === 'running').length), `of ${g.length} ${n.length === 1 ? n[0] : 'things'} running`]
  }
  // A summary such as "1721768 questions in 24 hours" starts with its own figure.
  const m = /^(\d+)\s+(\D.*)$/.exec(d.summary)
  return m ? [new Intl.NumberFormat([], { notation: 'compact', maximumFractionDigits: 2 }).format(+m[1]), m[2]] : undefined
}

const Updates = ({ n }: { n: number }) => n > 0 && <a href="#/updates"><Tag tone="info" icon="up">{n === 1 ? '1 update' : n + ' updates'}</Tag></a>

/** What a system's card shows. It gets more to say as the owner makes it larger. */
export function SystemBody({ s, w, h }: { s: System; w: number; h: number }) {
  const d = s.status.data
  const old = ['down', 'auth', 'cert'].includes(s.status.state)
  const issues = old ? [] : d?.issues ?? []
  const nodes = old ? [] : (d?.nodes ?? []).filter(n => !n.online || n.cpu >= 0 || n.memory >= 0)
  const small = h === 2
  const big = old ? undefined : headline(s)
  const problem = (n: number) => (
    <ul className="issues">
      {issues.slice(0, n).map(i => <li key={i.text}><Tag tone={i.level === 'bad' ? 'bad' : 'warn'}><span>{i.text}</span></Tag></li>)}
      {issues.length > n && <li><a href={'#//system/' + s.id}>{issues.length - n} more</a></li>}
    </ul>
  )

  if (old || !d) {
    return <>
      <StateTag state={s.status.state} />
      {s.status.message && <p>{s.status.message}</p>}
      {old && s.status.goodAt && <p className="m">Last seen {ago(s.status.goodAt)}</p>}
    </>
  }
  if (small) {
    return <>
      <p className="tile-big">{big ? <><b className="num">{big[0]}</b> <span className="m">{big[1]}</span></> : <span>{d.summary}</span>}</p>
      <div className="tile-foot">
        {issues.length === 1 ? problem(1) : <div className="lr"><StateTag state={s.status.state} /><Updates n={s.updates} /></div>}
      </div>
    </>
  }
  return <>
    <div className="tile-line"><StateTag state={s.status.state} /><span className="m">{d.summary}</span><Updates n={s.updates} /></div>
    {nodes.length > 1 ? <Nodes s={s} nodes={nodes} rich={w >= 6 && h >= 4} />
      : nodes.length === 1 ? nodes[0].online ? <One s={s} n={nodes[0]} /> : <Tag tone="bad">Offline</Tag>
        : big && !issues.length && <p className="tile-big"><b className="num">{big[0]}</b> <span className="m">{big[1]}</span></p>}
    {issues.length > 0 && problem(h >= 4 ? 5 : nodes.length > 1 ? 1 : 2)}
  </>
}

/** A reading of each node over the last day. */
function useDay(s: System) {
  const { data } = useLoad<History>(`/health/history/${s.id}?range=day`, 300)
  return (node: string, metric: 'cpu' | 'memory' = 'cpu') => data?.list.find(x => x.metric === metric && x.node === node)?.points
}

function Spark({ points, name, what = 'processor' }: { points?: Point[]; name: string; what?: string }) {
  if (!points || points.length < 2) return <div className="spark" />
  const top = Math.max(20, ...points.map(p => p[1]))
  const t0 = points[0][0], t1 = points.at(-1)![0]
  const at = points.map(p => `${((p[0] - t0) / (t1 - t0) * 200).toFixed(1)} ${(39 - p[1] / top * 38).toFixed(1)}`)
  const peak = Math.round(Math.max(...points.map(p => p[3])))
  return (
    <svg className="spark" viewBox="0 0 200 40" preserveAspectRatio="none" role="img" aria-label={`${name}: ${what} over the last day, at most ${peak}%`}>
      <path vectorEffect="non-scaling-stroke" d={'M' + at.join('L')} />
    </svg>
  )
}

const One = ({ s, n }: { s: System; n: Node }) => (
  <>
    <SparkOf s={s} n={n} />
    <div className="tile-pair">
      {n.cpu >= 0 && <p><b className="num">{pct(n.cpu)}</b> <span className="m">processor</span></p>}
      {n.memory >= 0 && <p><b className="num">{pct(n.memory)}</b> <span className="m">memory</span></p>}
    </div>
  </>
)
function SparkOf({ s, n }: { s: System; n: Node }) {
  const metric = n.cpu >= 0 ? 'cpu' : 'memory'
  return <Spark points={useDay(s)(n.name, metric)} name={s.name} what={metric === 'cpu' ? 'processor' : 'memory'} />
}

function Nodes({ s, nodes, rich }: { s: System; nodes: Node[]; rich: boolean }) {
  return rich ? <RichNodes s={s} nodes={nodes} /> : (
    <table className="tile-nodes">
      <thead><tr><th>Node</th><th className="r">Processor</th><th className="r">Memory</th></tr></thead>
      <tbody>{nodes.map(n => <tr key={n.name}><td><b>{n.name}</b></td>{n.online ? <><td className="r num">{pct(n.cpu)}</td><td className="r num">{pct(n.memory)}</td></> : <td colSpan={2} className="r"><Tag tone="bad">Offline</Tag></td>}</tr>)}</tbody>
    </table>
  )
}

function RichNodes({ s, nodes }: { s: System; nodes: Node[] }) {
  const day = useDay(s)
  return (
    <div className="tile-cols">
      {nodes.map(n => (
        <div key={n.name}>
          <b className="cut">{n.name}</b>
          {n.online ? <>
            <p className="tile-read"><b className="num">{pct(n.cpu)}</b> <span className="m">processor</span></p>
            <Spark points={day(n.name)} name={n.name} />
            <Meter label="Memory" value={n.memory} />
          </> : <Tag tone="bad">Offline</Tag>}
        </div>
      ))}
    </div>
  )
}
