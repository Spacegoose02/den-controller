import { useState } from 'react'
import { api, type System } from '../api'
import { Charts } from '../Chart'
import type { Page } from '../extend'
import { useLoad, type Alert, type Alerts, type Notify } from '../health'
import { NotifyForm } from '../Notify'
import { ago, Button, Card, Dialog, Note, StateTag, Tag, uptime, useAction, when } from '../ui'

export const page: Page = { id: 'health', name: 'Health', icon: { path: 'M3 12h4l3-8 4 16 3-8h4' }, order: 10, Component: Health }

// A tap on a notification, when the app is already open.
if ('serviceWorker' in navigator) navigator.serviceWorker.addEventListener('message', e => { if (e.data === 'health') location.hash = '#/health' })

const about: Record<string, string> = {
  state: 'Reachable', disk: 'Disk', temp: 'Temperature', space: 'Storage space', ups: 'UPS', guest: 'App or VM', load: 'Load', other: 'Other', event: 'Event',
}

function Health({ path }: { path: string[] }) {
  if (path[1] === 'notifications') return <NotifyForm />
  return <Overview />
}

function Overview() {
  const alerts = useLoad<Alerts>('/health/alerts', 10)
  const systems = useLoad<System[]>('/systems', 10)
  const notify = useLoad<Notify>('/health/notify', 300)
  const [pick, setPick] = useState('')
  const [quiet, setQuiet] = useState<{ title: string; path: string }>()
  const { busy, error, run } = useAction()
  const reload = () => { alerts.reload(); systems.reload() }
  const problem = alerts.error || systems.error
  if (!alerts.data || !systems.data) return problem ? <Note tone="bad">{problem}</Note> : <p className="onbg">Loading…</p>

  const { open, mutes } = alerts.data
  const list = systems.data
  const bad = open.filter(a => a.level === 'bad').length
  const s = list.find(x => x.id === pick) ?? list[0]
  const n = notify.data
  return (
    <>
      <div className="head">
        <div><h1>Health</h1><p>{open.length === 0 ? 'No open alerts' : `${open.length} open alert${open.length === 1 ? '' : 's'}${bad ? `, ${bad} serious` : ''}`}</p></div>
        <a className="btn" href="#/health/notifications">Notifications</a>
      </div>
      {(problem || error) && <Note tone="bad">{problem || error}</Note>}
      {n && !n.devices.length && !n.ntfyOn && <Note tone="warn">Alerts only show here so far. <a href="#/health/notifications">Get them on your phone</a>, so you hear about a problem while you're away.</Note>}
      {n && (n.last.error || n.devices.some(d => d.error)) && <Note tone="bad">The last notification didn't reach every device. <a href="#/health/notifications">See why</a>.</Note>}
      {open.length > 0 && (
        <Card title="Open alerts" className="flush">
          <table>
            <thead><tr><th>Alert</th><th className="hide">Since</th><th className="r">Phone</th></tr></thead>
            <tbody>{open.map(a => (
              <tr key={a.id}>
                <td><LevelTag a={a} /> <b>{a.system}</b><div>{a.text}</div><div className="m only-phone">{ago(a.startedAt)}</div></td>
                <td className="hide nowrap">{ago(a.startedAt)}</td>
                <td className="r health-act">{a.snoozedUntil && a.snoozedUntil * 1000 > Date.now()
                  ? <><div className="m">Snoozed until {when(a.snoozedUntil)}</div><Button disabled={busy} onClick={() => run(async () => { await api('POST', `/health/alerts/${a.id}/snooze`, { hours: 0 }); reload() })}>End snooze</Button></>
                  : <Button onClick={() => setQuiet({ title: 'Snooze this alert', path: `/health/alerts/${a.id}/snooze` })}>Snooze</Button>}</td>
              </tr>
            ))}</tbody>
          </table>
        </Card>
      )}
      {list.length === 0
        ? <Card title="Nothing to watch yet"><p>Connect a system first. The controller then checks it every 30 seconds.</p><a className="btn main" href="#//add">Add a system</a></Card>
        : <>
          <Card title="Right now" className="flush">
            <table>
              <thead><tr><th>System</th><th className="hide r">Processor</th><th className="hide r">Memory</th><th className="hide r">Hottest</th><th className="hide r">Fullest</th><th className="hide">UPS</th><th className="r">Phone</th></tr></thead>
              <tbody>{list.map(x => <Row key={x.id} s={x} until={mutes[x.id]} busy={busy} mute={() => setQuiet({ title: `Mute ${x.name}`, path: '/health/mute/' + x.id })}
                unmute={() => run(async () => { await api('POST', '/health/mute/' + x.id, { hours: 0 }); reload() })} />)}</tbody>
            </table>
          </Card>
          <Card title="History">
            {list.length > 1 && <div className="health-pick"><select aria-label="System" value={s.id} onChange={e => setPick(e.target.value)}>{list.map(x => <option key={x.id} value={x.id}>{x.name}</option>)}</select></div>}
            <Charts key={s.id} system={s.id} />
          </Card>
        </>}
      <Past />
      {quiet && <Quiet {...quiet} done={() => { setQuiet(undefined); reload() }} />}
    </>
  )
}

const LevelTag = ({ a }: { a: Alert }) =>
  a.level === 'bad' ? <Tag tone="bad">Problem</Tag> : a.level === 'warn' ? <Tag tone="warn">Warning</Tag> : <Tag tone="ok">Good news</Tag>

function Row({ s, until, busy, mute, unmute }: { s: System; until?: number; busy: boolean; mute: () => void; unmute: () => void }) {
  const d = ['down', 'auth', 'cert'].includes(s.status.state) ? undefined : s.status.data
  const most = <T,>(l: T[] | null | undefined, f: (x: T) => number) => (l ?? []).reduce<T | undefined>((a, b) => (f(b) > (a ? f(a) : 0) ? b : a), undefined)
  const cpu = most(d?.nodes, n => n.cpu), mem = most(d?.nodes, n => n.memory)
  const hot = most([...(d?.stores ?? []).map(x => ({ name: x.name, temp: x.temp })), ...(d?.nodes ?? []).map(x => ({ name: 'processor', temp: x.temp }))], x => x.temp)
  const full = most(d?.stores, x => (x.total > 0 ? x.used / x.total : 0))
  const pct = (v?: number) => (v === undefined || v < 0 ? <span className="m">Unknown</span> : <span className="num">{Math.round(v)}%</span>)
  const cells: [string, React.ReactNode][] = [
    ['Processor', pct(cpu?.cpu)],
    ['Memory', pct(mem?.memory)],
    ['Hottest', hot ? <><span className="num">{hot.temp} °C</span> <span className="m">{hot.name}</span></> : <span className="m">Unknown</span>],
    ['Fullest', full ? <>{pct(full.used / full.total * 100)} <span className="m">{full.name}</span></> : <span className="m">Unknown</span>],
    ['UPS', d?.ups?.length ? d.ups.map(u => <div key={u.id}>{u.state === 'online' ? 'On mains' : u.state === 'battery' || u.state === 'low' ? <Tag tone="bad">On battery</Tag> : u.state === 'off' ? 'Switched off' : 'Unknown'}
      {u.charge >= 0 && <span className="m">, {Math.round(u.charge)}%{u.state !== 'online' && u.runtime > 0 && `, ${uptime(u.runtime)} left`}</span>}</div>) : <span className="m">None</span>],
  ]
  return (
    <tr>
      <td>
        <a href={'#//system/' + s.id}><b>{s.name}</b></a><div><StateTag state={s.status.state} /></div>
        {d && <dl className="health-cells only-phone">{cells.map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>}
      </td>
      {cells.map(([k, v], i) => <td key={k} className={'hide' + (i < 4 ? ' r' : '')}>{d ? v : ''}</td>)}
      <td className="r health-act">{until ? <><div className="m">Muted until {when(until)}</div><Button disabled={busy} onClick={unmute}>Unmute</Button></> : <Button onClick={mute}>Mute</Button>}</td>
    </tr>
  )
}

function Quiet({ title, path, done }: { title: string; path: string; done: () => void }) {
  const { busy, error, run } = useAction()
  return (
    <Dialog title={title} onClose={done}>
      <p>Your phone stays quiet for this long. Alerts still show on this page, and you're told about whatever is still wrong when the time is up.</p>
      {error && <Note tone="bad">{error}</Note>}
      <div className="row">
        {([['1 hour', 1], ['8 hours', 8], ['1 day', 24], ['1 week', 168], ['30 days', 720]] as const).map(([name, hours]) =>
          <Button key={hours} disabled={busy} onClick={async () => { if (await run(() => api('POST', path, { hours }))) done() }}>{name}</Button>)}
        <Button onClick={done}>Cancel</Button>
      </div>
    </Dialog>
  )
}

function Past() {
  const first = useLoad<Alert[]>('/health/alerts/past', 30)
  const [older, setOlder] = useState<Alert[]>([])
  const [end, setEnd] = useState(false)
  const { busy, error, run } = useAction()
  if (!first.data?.length) return null
  const low = older.length ? older[0].id : Infinity
  const list = [...first.data.filter(a => a.id > low), ...older]
  const more = !end && (older.length > 0 || first.data.length === 50)
  return (
    <Card title="Past alerts" className="flush">
      <table>
        <thead><tr><th>Alert</th><th className="hide">About</th><th>When</th></tr></thead>
        <tbody>{list.map(a => (
          <tr key={a.id}>
            <td><LevelTag a={a} /> <b>{a.system}</b><div>{a.text}</div></td>
            <td className="hide">{about[a.about] ?? a.about}</td>
            <td>{when(a.startedAt)}{a.about !== 'event' && <div className="m">for {uptime(Math.max(60, a.endedAt! - a.startedAt))}</div>}</td>
          </tr>
        ))}</tbody>
      </table>
      {(more || error) && <div className="pad">{error && <Note tone="bad">{error}</Note>}
        <Button disabled={busy} onClick={() => run(async () => {
          const next = await api<Alert[]>('GET', '/health/alerts/past?before=' + list.at(-1)!.id)
          setOlder([...list, ...next])
          setEnd(next.length < 50)
        })}>Show older</Button></div>}
    </Card>
  )
}
