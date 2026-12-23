import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { useLoad, type History, type Point, type Range, type Series } from './health'
import { Button, Note } from './ui'
import './chart.css'

const kinds: { metric: string; title: string; unit: string; top?: number; pick?: string }[] = [
  { metric: 'cpu', title: 'Processor', unit: '%', top: 100 },
  { metric: 'memory', title: 'Memory', unit: '%', top: 100 },
  { metric: 'temp', title: 'Temperature', unit: ' °C' },
  { metric: 'used', title: 'Storage used', unit: '%', top: 100 },
  { metric: 'charge', title: 'UPS battery', unit: '%', top: 100 },
  { metric: 'load', title: 'UPS load', unit: '%', top: 100 },
]
const ranges: [Range, string, string][] = [['day', 'Day', 'day'], ['week', 'Week', '7 days'], ['month', 'Month', '30 days'], ['year', 'Year', 'year']]
const label = (s: Series) => [s.name, s.node].filter(Boolean).join(' on ')
const last = (s: Series) => s.points.at(-1)![1]

/** Charts of one system's readings. */
export function Charts({ system }: { system: string }) {
  const [range, setRange] = useState<Range>('day')
  const { data: h, error } = useLoad<History>(`/health/history/${system}?range=${range}`, 60)
  // The previous charts stay, dimmed, until the new ones are here.
  const stale = !!h && h.to - h.from !== { day: 1, week: 7, month: 30, year: 365 }[range] * 86400
  const up = h?.list.find(s => s.metric === 'up')?.points
  const shown = h ? kinds.map(k => ({ ...k, list: h.list.filter(s => s.metric === k.metric) })).filter(k => k.list.length) : []
  return (
    <>
      <div className="lr wrap">
        <div className="row" role="group" aria-label="Time range">
          {ranges.map(([id, name]) => <Button key={id} look={id === range ? 'main' : undefined} aria-pressed={id === range} onClick={() => setRange(id)}>{name}</Button>)}
        </div>
        {up && !stale && <span>Reachable <b className="num">{share(up)}</b> of the last {ranges.find(r => r[0] === range)![2]}</span>}
      </div>
      {error && <Note tone="bad">{error}</Note>}
      {h && !shown.length && !stale && <p className="m">{range === 'day' ? 'Nothing yet. The first points appear about five minutes after the controller first reads this system.' : 'Nothing yet. This range fills in hour by hour.'}</p>}
      <div className={'charts' + (stale ? ' stale' : '')}>
        {h && shown.map(k => <Metric key={k.metric} title={k.title} unit={k.unit} top={k.top} list={k.list} h={h} />)}
      </div>
    </>
  )
}

/** Rounds down, so that a short outage never shows as 100%. */
const share = (p: Point[]) => {
  const v = p.reduce((n, x) => n + x[1], 0) / p.length
  return (v >= 100 ? '100' : (Math.floor(v * 10) / 10).toFixed(1)) + '%'
}

function Metric({ title, unit, top, list, h }: { title: string; unit: string; top?: number; list: Series[]; h: History }) {
  const [want, setWant] = useState('')
  // Until one is chosen, show the highest, because that is where trouble starts.
  const s = list.find(x => label(x) === want) ?? list.reduce((a, b) => (last(b) > last(a) ? b : a))
  return (
    <figure className="chart">
      <figcaption>
        <b>{title}</b>
        {list.length > 1
          ? <select aria-label={title + ' of'} value={label(s)} onChange={e => setWant(e.target.value)}>{list.map(x => <option key={label(x)}>{label(x)}</option>)}</select>
          : s.name && <span className="m">{label(s)}</span>}
      </figcaption>
      <Line name={`${title} ${label(s)}`} points={s.points} unit={unit} top={top} h={h} />
    </figure>
  )
}

const H = 132, L = 38, B = 20, T = 8, R = 6
const time = (t: number, step: number) => new Date(t * 1000).toLocaleString([], step >= 86400 ? { dateStyle: 'medium' } : { weekday: 'short', day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' })

function Line({ name, points, unit, top, h }: { name: string; points: Point[]; unit: string; top?: number; h: History }) {
  const box = useRef<HTMLDivElement>(null)
  const [w, setW] = useState(320)
  const [at, setAt] = useState<number>()
  const [table, setTable] = useState(false)
  useEffect(() => {
    const o = new ResizeObserver(e => setW(Math.max(200, e[0].contentRect.width)))
    o.observe(box.current!)
    return () => o.disconnect()
  }, [])

  const low = top ? 0 : Math.floor((Math.min(...points.map(p => p[2])) - 2) / 10) * 10
  const high = top ?? Math.ceil((Math.max(...points.map(p => p[3])) + 2) / 10) * 10
  // Each point stands for the time up to the next one, so it sits in the middle.
  const x = (t: number) => L + Math.min(1, Math.max(0, (t + h.step / 2 - h.from) / (h.to - h.from))) * (w - L - R)
  const y = (v: number) => T + (1 - (v - low) / (high - low)) * (H - T - B)

  // A hole in the readings is a hole in the line.
  const runs: Point[][] = []
  points.forEach((p, i) => { if (i && p[0] - points[i - 1][0] <= h.step * 1.5) runs.at(-1)!.push(p); else runs.push([p]) })
  const xy = (p: Point, i: number) => `${x(p[0]).toFixed(1)},${y(p[i]).toFixed(1)}`

  const n = w > 420 ? 4 : 3
  const ticks = Array.from({ length: n }, (_, i) => h.from + (h.to - h.from) * (i + 0.5) / n)
  const day = h.to - h.from <= 86400
  const now = at !== undefined && points[at] ? points[at] : undefined
  const end = points.at(-1)!
  const say = (v: number) => (unit === '%' && v > 0 && v < 10 ? v.toFixed(1) : Math.round(v)) + unit
  const text = (p: Point) => `${say(p[1])}${Math.round(p[2]) === Math.round(p[3]) ? '' : `, from ${say(p[2])} to ${say(p[3])}`}`

  const point = (e: PointerEvent<SVGSVGElement>) => {
    const px = e.clientX - e.currentTarget.getBoundingClientRect().left
    let best = 0
    points.forEach((p, i) => { if (Math.abs(x(p[0]) - px) < Math.abs(x(points[best][0]) - px)) best = i })
    setAt(best)
  }
  const key = (e: KeyboardEvent) => {
    const step = { ArrowLeft: -1, ArrowRight: 1, Home: -Infinity, End: Infinity }[e.key]
    if (step === undefined) return
    e.preventDefault()
    setAt(Math.min(points.length - 1, Math.max(0, (at ?? points.length - 1) + step)))
  }
  return (
    <div ref={box}>
      <p className="read" aria-live={at === undefined ? 'off' : 'polite'}>
        <b className="num">{now ? text(now) : say(end[1])}</b> <span className="m">{now ? time(now[0], h.step) : h.to - end[0] < h.step * 3 ? 'latest' : time(end[0], h.step)}</span>
      </p>
      <svg width={w} height={H} role="img" aria-label={`${name}, latest ${say(end[1])}. Use the arrow keys to read other times.`} tabIndex={0}
        onPointerMove={point} onPointerDown={point} onPointerLeave={() => setAt(undefined)} onKeyDown={key} onBlur={() => setAt(undefined)}>
        {[low, (low + high) / 2, high].map(v => <g key={v}><line className="grid-line" x1={L} x2={w - R} y1={y(v)} y2={y(v)} /><text x={L - 6} y={y(v) + 4} textAnchor="end">{v}{unit.trim().replace(' C', '').replace('°C', '°')}</text></g>)}
        {ticks.map(t => <text key={t} x={L + (t - h.from) / (h.to - h.from) * (w - L - R)} y={H - 4} textAnchor="middle">{new Date(t * 1000).toLocaleString([], day ? { hour: 'numeric', minute: '2-digit' } : { day: 'numeric', month: 'short' })}</text>)}
        {runs.map(r => <g key={r[0][0]}>
          {r.length > 1 && <polygon className="band" points={[...r.map(p => xy(p, 3)), ...r.toReversed().map(p => xy(p, 2))].join(' ')} />}
          {r.length > 1 ? <polyline className="line" points={r.map(p => xy(p, 1)).join(' ')} /> : <circle className="dot" cx={x(r[0][0])} cy={y(r[0][1])} r="2.5" />}
        </g>)}
        {now && <><line className="cross" x1={x(now[0])} x2={x(now[0])} y1={T} y2={H - B} /><circle className="dot ring" cx={x(now[0])} cy={y(now[1])} r="4.5" /></>}
      </svg>
      <details onToggle={e => setTable(e.currentTarget.open)}>
        <summary className="m">Show numbers</summary>
        {table && <div className="numbers"><table><thead><tr><th>Time</th><th className="r">Average</th><th className="r">Lowest</th><th className="r">Highest</th></tr></thead>
          <tbody>{points.toReversed().map(p => <tr key={p[0]}><td>{time(p[0], h.step)}</td>{[1, 2, 3].map(i => <td key={i} className="r num">{say(p[i])}</td>)}</tr>)}</tbody></table></div>}
      </details>
    </div>
  )
}
