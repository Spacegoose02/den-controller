import { useEffect, useId, useState, type ReactNode } from 'react'
import { api, ApiError, type UPS } from '../api'
import type { Page } from '../extend'
import { ago, Button, Card, Dialog, Field, Note, Tag, useAction, when } from '../ui'
import './Shutdown.css'

export const page: Page = { id: 'shutdown', name: 'Shutdown', icon: { path: 'M12 3v9M7 6a8 8 0 1010 0' }, order: 60, Component: Shutdown }

type Guest = { name: string; error?: string }
type Step = { kind: string; title: string; guests?: Guest[]; last?: boolean; state: 'waiting' | 'running' | 'done' | 'skipped' | 'failed' | 'handed'; detail?: string }
type Run = {
  id: number; kind: string; title: string; actor: string; began: number; ended?: number; message?: string; steps: Step[]
  state: 'running' | 'done' | 'failed' | 'stopped' | 'handed'; stopped?: Guest[]; arrays?: string[]
}
type Plan = { title: string; steps: Step[]; blockers: string[]; warnings: string[]; hash: string }
type Target = {
  id: string; system: string; name: string; kindName: string; state: string; control: boolean; included: boolean; host: boolean; carrier: boolean
  array?: { state: string; busy?: string }
  access: { suggested: string; address?: string; fingerprint?: string; command?: string; ready: boolean; checkedAt?: number; error?: string }
}
type Auto = { on: boolean; system: string; ups: string; charge: number; minutes: number; after: number; host: boolean }
type State = {
  targets: Target[]; known: boolean; settings: { host: string; auto: Auto }; watch: string; gaps: string[]; active?: Run; runs: Run[]
  guests: { key: string; system: string; name: string; kind: string; leave: boolean }[]
  ups: { system: string; systemName: string; fresh: boolean; reading: UPS }[]
}
type Ask = { kind: 'array' | 'server' | 'all' | 'back'; target: string }

function Shutdown() {
  const [s, setS] = useState<State>()
  const [problem, setProblem] = useState('')
  const [ask, setAsk] = useState<Ask>()
  const [setup, setSetup] = useState<string>()
  const load = async (background = true) => {
    try {
      setS(await api<State>('GET', '/shutdown', undefined, background))
      setProblem('')
    } catch (e) {
      setProblem((e as Error).message)
    }
  }
  const running = !!s?.active
  useEffect(() => { void load(false) }, [])
  useEffect(() => {
    const t = setInterval(() => { if (!document.hidden) void load() }, running ? 1500 : 10_000)
    return () => clearInterval(t)
  }, [running])
  if (!s) return problem ? <Note tone="bad">{problem}</Note> : <p className="onbg">Loading…</p>
  const target = s.targets.find(t => t.id === setup)
  const back = s.runs.some(r => r.stopped?.length || r.arrays?.length)
  return (
    <>
      <div className="head">
        <div><h1>Shutdown</h1><p>Virtual machines and containers first, then the array, then the servers</p></div>
        {s.targets.length > 0 && <Button look="danger" disabled={running} onClick={() => setAsk({ kind: 'all', target: '' })}>Shut down everything</Button>}
      </div>
      {problem && <Note tone="bad">{problem}{s.active?.state === 'running' && ' If the controller runs on a server that is shutting down, this is expected.'}</Note>}
      {s.active && <RunCard r={s.active} load={load} />}
      {s.targets.length === 0 && <Card title="No servers yet"><p>Connect an Unraid, Proxmox or Procyon server first.</p><a className="btn main" href="#//add">Add a system</a></Card>}
      {s.targets.length > 0 && <>
        <Card title="Servers">
          <ul className="list">{s.targets.map(t => (
            <li key={t.id} className="shutdown-server">
              <div>
                <b>{t.name}</b> <span className="m">{t.kindName}{t.host && ', runs this controller'}</span>
                <div className="row">
                  {t.array && (t.array.state === 'started' ? <Tag tone="ok">Array started</Tag> : t.array.state === 'stopped' ? <Tag tone="idle" icon="stopped">Array stopped</Tag> : <Tag tone="bad">Array has a problem</Tag>)}
                  <AccessTag t={t} />
                </div>
              </div>
              <div className="row">
                {t.array && (t.array.state === 'stopped'
                  ? <Button icon="play" disabled={running} onClick={() => setAsk({ kind: 'back', target: t.id })}>Start array</Button>
                  : <Button icon="stopped" disabled={running} onClick={() => setAsk({ kind: 'array', target: t.id })}>Stop array</Button>)}
                <Button onClick={() => setSetup(t.id)}>{t.access.ready ? 'Shutdown access' : 'Set up access'}</Button>
                {t.access.ready && <Button look="danger" disabled={running} onClick={() => setAsk({ kind: 'server', target: t.id })}>Shut down</Button>}
              </div>
            </li>
          ))}</ul>
          <p className="m">Stopping an array needs controls for that server. Shutting a server down needs shutdown access, an SSH key that can do nothing else.</p>
        </Card>
        <div className="grid two">
          <Order key={JSON.stringify([s.targets.map(t => [t.id, t.included]), s.settings.host, s.guests])} s={s} load={load} />
          <PowerCut key={JSON.stringify([s.settings.auto, s.ups.map(u => u.system + u.reading.id)])} s={s} load={load} />
        </div>
      </>}
      {s.runs.length > 0 && (
        <Card title="Last runs">
          {back && <Button icon="play" disabled={running} onClick={() => setAsk({ kind: 'back', target: '' })}>Start again what was stopped</Button>}
          {s.runs.filter(r => r.id !== s.active?.id).map(r => (
            <details key={r.id}>
              <summary><RunTag r={r} /> <b>{r.title}</b> <span className="m">{when(r.began)}{r.ended ? `, took ${took(r.ended - r.began)}` : ''}</span></summary>
              {r.message && <p>{r.message}</p>}
              <Steps steps={r.steps} />
            </details>
          ))}
        </Card>
      )}
      {ask && <PlanDialog ask={ask} close={() => setAsk(undefined)} load={load} />}
      {target && <Access key={target.id} t={target} close={() => setSetup(undefined)} load={load} />}
    </>
  )
}

const took = (s: number) => s < 90 ? `${s} s` : `${Math.round(s / 60)} min`

const AccessTag = ({ t }: { t: Target }) =>
  t.access.ready ? (t.access.error ? <Tag tone="warn">Shutdown access failed its last check</Tag> : <Tag tone="ok">Shutdown access works</Tag>)
    : t.access.address ? <Tag tone="warn">Shutdown access isn't finished</Tag> : <Tag tone="idle">No shutdown access</Tag>

const RunTag = ({ r }: { r: Run }) =>
  r.state === 'done' ? <Tag tone="ok">Done</Tag>
    : r.state === 'failed' ? <Tag tone="bad">Failed</Tag>
      : r.state === 'stopped' ? <Tag tone="idle">Stopped</Tag>
        : r.state === 'handed' ? <Tag tone="info">Server told to shut down</Tag>
          : <Tag tone="info" icon="sync">Running</Tag>

const stepTag: Record<Step['state'], ReactNode> = {
  waiting: <Tag tone="idle">Waiting</Tag>,
  running: <Tag tone="info" icon="sync">Working</Tag>,
  done: <Tag tone="ok">Done</Tag>,
  skipped: <Tag tone="idle">Skipped</Tag>,
  failed: <Tag tone="bad">Failed</Tag>,
  handed: <Tag tone="info">Sent</Tag>,
}

/** The steps of a run, or with plan set, the ones that would run. */
const Steps = ({ steps, plan }: { steps: Step[]; plan?: boolean }) => (
  <ol className="shutdown-steps">{steps.map((s, i) => (
    <li key={i}>
      <div className="lr"><b>{i + 1}. {s.title}</b>{!plan && stepTag[s.state]}</div>
      {s.guests && <div className="m">{s.guests.map(g => g.name).join(', ')}</div>}
      {s.detail && <div>{s.detail}</div>}
    </li>
  ))}</ol>
)

function RunCard({ r, load }: { r: Run; load: () => Promise<void> }) {
  const { busy, error, run } = useAction()
  return (
    <Card title={r.title} side={<RunTag r={r} />}>
      {r.message && <Note>{r.message}</Note>}
      <div role="status"><Steps steps={r.steps} /></div>
      {error && <Note tone="bad">{error}</Note>}
      <Button disabled={busy} onClick={() => run(async () => { await api('POST', '/shutdown/stop'); await load() })}>Stop here</Button>
      <p className="m">What is already stopping still stops. Nothing after it does.</p>
    </Card>
  )
}

function PlanDialog({ ask, close, load }: { ask: Ask; close: () => void; load: () => Promise<void> }) {
  const [plan, setPlan] = useState<Plan>()
  const { busy, error, run } = useAction()
  const look = async () => setPlan(await api<Plan>('POST', '/shutdown/plan', ask))
  useEffect(() => { void run(look) }, []) // eslint-disable-line
  const go = async () => {
    try {
      await api('POST', '/shutdown/runs', { ...ask, hash: plan!.hash })
    } catch (e) {
      if (e instanceof ApiError && e.code === 'input') await look() // show what changed
      throw e
    }
    await load()
    close()
  }
  const blocked = !plan || plan.blockers.length > 0
  return (
    <Dialog title={plan ? plan.title + (blocked || ask.kind === 'back' ? '' : '?') : 'Looking…'} onClose={close}>
      {plan?.blockers.map(b => <Note key={b} tone="bad">{b}.</Note>)}
      {plan && !blocked && <>
        <p>{ask.kind === 'back' ? 'These steps run one after another.' : 'These steps run one after another. If one fails, the rest stays on and you see why.'}</p>
        <Steps steps={plan.steps} plan />
      </>}
      {!!plan?.warnings.length && <ul className="issues">{plan.warnings.map(w => <li key={w}><Tag tone="warn">{w}.</Tag></li>)}</ul>}
      {error && <Note tone="bad">{error}</Note>}
      <div className="row">
        {!blocked && <Button look={ask.kind === 'back' ? 'main' : 'danger'} disabled={busy} onClick={() => run(go)}>{ask.kind === 'back' ? 'Start' : plan.title}</Button>}
        <Button onClick={close}>{blocked ? 'Close' : 'Cancel'}</Button>
      </div>
    </Dialog>
  )
}

function Access({ t, close, load }: { t: Target; close: () => void; load: () => Promise<void> }) {
  const [address, setAddress] = useState(t.access.address?.replace(/:22$/, '') ?? t.access.suggested)
  const [again, setAgain] = useState(false)
  const [copied, setCopied] = useState(false)
  const { busy, error, run, form } = useAction()
  const a = t.access
  const first = !a.address || again
  return (
    <Dialog title={`Shutdown access for ${t.name}`} onClose={close}>
      {first ? (
        <form onSubmit={form(async () => { await api('PUT', '/shutdown/access', { target: t.id, address }); await load(); setAgain(false) })}>
          <p>The controller makes an SSH key that can only shut this server down. It works during a power cut too, when nobody is there to unlock the vault.</p>
          <p>SSH has to be on. In Unraid, that is Settings → Management Access.</p>
          <Field label="Address for SSH" help="An IP address is best, because names may stop working during a shutdown" autoComplete="off" spellCheck={false} autoCapitalize="none" value={address} onChange={e => setAddress(e.target.value)} required />
          {again && <Note tone="warn">The old key stops working here. Remove its line from /root/.ssh/authorized_keys on the server.</Note>}
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button type="submit" look="main" disabled={busy}>{busy ? 'Connecting…' : 'Make the key'}</Button><Button onClick={close}>Cancel</Button></div>
        </form>
      ) : <>
        {a.ready && !a.error && <Note tone="ok">It works{a.checkedAt ? `, checked ${ago(a.checkedAt)}` : ''}. The key can shut the server down and nothing else.</Note>}
        {!a.ready && <>
          <p>1. Open a terminal on {t.name} as root, and run this whole line:</p>
          <code className="shutdown-command">{a.command}</code>
          {navigator.clipboard && <Button onClick={() => run(async () => { await navigator.clipboard.writeText(a.command!); setCopied(true) })}>{copied ? 'Copied' : 'Copy'}</Button>}
          <p>2. It prints a few fingerprints. One of them has to be this one. If none is, another machine answered: stop here.</p>
          <code>{a.fingerprint}</code>
          <p>3. Check it. This doesn't shut anything down.</p>
        </>}
        {(error || a.error) && <Note tone="bad">{error || a.error}</Note>}
        <div className="row">
          <Button look={a.ready ? undefined : 'main'} disabled={busy} onClick={() => run(async () => { try { await api('POST', '/shutdown/access/check', { target: t.id }) } finally { await load() } })}>{busy ? 'Checking…' : 'Check'}</Button>
          <Button onClick={() => setAgain(true)}>Make a new key</Button>
          <Button disabled={busy} onClick={() => run(async () => { await api('DELETE', '/shutdown/access', { target: t.id }); await load(); close() })}>Remove</Button>
          <Button onClick={close}>Close</Button>
        </div>
      </>}
    </Dialog>
  )
}

function Select({ label, help, value, change, children }: { label: string; help?: string; value: string; change: (v: string) => void; children: ReactNode }) {
  const id = useId()
  return (
    <div className="field shutdown-field">
      <label htmlFor={id}>{label}</label>
      <select id={id} value={value} onChange={e => change(e.target.value)}>{children}</select>
      {help && <small>{help}</small>}
    </div>
  )
}

function Order({ s, load }: { s: State; load: () => Promise<void> }) {
  const [list, setList] = useState(s.targets)
  const [host, setHost] = useState(s.settings.host)
  const [leave, setLeave] = useState(() => Object.fromEntries(s.guests.map(g => [g.key, g.leave])))
  const [touched, setTouched] = useState(false)
  const { busy, error, run } = useAction()
  const edit = <A extends unknown[]>(f: (...a: A) => void) => (...a: A) => { setTouched(true); f(...a) }
  const move = edit((i: number, by: number) => setList(l => { const n = [...l]; [n[i], n[i + by]] = [n[i + by], n[i]]; return n }))
  const found = s.targets.find(t => t.host)
  const save = () => run(async () => {
    await api('PUT', '/shutdown/settings', { host, leave, order: list.map(t => t.id), included: Object.fromEntries(list.map(t => [t.id, t.included])) })
    setTouched(false)
    await load()
  })
  const left = s.guests.filter(g => leave[g.key])
  return (
    <Card title="Order">
      <p>Used for "Shut down everything" and for power cuts. The server that runs this controller always goes last.</p>
      <ul className="list">{list.map((t, i) => (
        <li key={t.id}>
          <label className="check"><input type="checkbox" checked={t.included} onChange={edit(() => setList(l => l.map(x => x.id === t.id ? { ...x, included: !x.included } : x)))} />{t.name}{t.host && ' (last)'}</label>
          {!t.host && <div className="row">
            <Button aria-label={`Move ${t.name} up`} disabled={i === 0} icon="up" onClick={() => move(i, -1)} />
            <Button aria-label={`Move ${t.name} down`} disabled={i === list.length - 1 || list[i + 1].host} icon="down" onClick={() => move(i, 1)} />
          </div>}
        </li>
      ))}</ul>
      <Select label="The controller runs on" value={host} change={edit(setHost)} help={s.known ? undefined : "The controller couldn't work this out by itself, so choose one."}>
        <option value="">{found && !s.settings.host ? `Found by itself: ${found.name}` : 'Find it by itself'}</option>
        {s.targets.map(t => <option key={t.id} value={t.id}>{t.name}</option>)}
        <option value="elsewhere">None of these</option>
      </Select>
      <details>
        <summary>Left for their server to stop: {left.length ? left.map(g => g.name).join(', ') : 'none'}</summary>
        <p className="m">Tick what other machines need to reach each other, such as a firewall, DNS or a reverse proxy. It keeps running until its server goes down.</p>
        <div className="shutdown-leave">{s.guests.map(g => (
          <label key={g.key} className="check"><input type="checkbox" checked={leave[g.key] ?? false} onChange={edit(() => setLeave(l => ({ ...l, [g.key]: !l[g.key] })))} /><span>{g.name} <span className="m">{g.system}</span></span></label>
        ))}</div>
      </details>
      {error && <Note tone="bad">{error}</Note>}
      {touched && <div className="row"><Button look="main" disabled={busy} onClick={save}>Save</Button><span className="m">Not saved yet</span></div>}
    </Card>
  )
}

function PowerCut({ s, load }: { s: State; load: () => Promise<void> }) {
  const [a, setA] = useState(() => {
    const x = s.settings.auto
    return x.system || !s.ups[0] ? x : { ...x, system: s.ups[0].system, ups: s.ups[0].reading.id }
  })
  const { busy, error, run, form } = useAction()
  const on = s.settings.auto.on
  const store = async (on: boolean) => { await api('PUT', '/shutdown/auto', { on, system: a.system, ups: a.ups, charge: a.charge, minutes: a.minutes, after: a.after, host: a.host }); await load() }
  const host = s.targets.find(t => t.host)
  const number = (key: 'charge' | 'minutes' | 'after', label: string, help: string, min: number, max: number) =>
    <Field label={label} help={help} type="number" inputMode="numeric" min={min} max={max} value={a[key]} onChange={e => setA({ ...a, [key]: Number(e.target.value) })} required />
  return (
    <Card title="Power cut" side={on ? <Tag tone="ok">On</Tag> : 'Off'}>
      <p>When the UPS has been on battery long enough, the controller shuts down the ticked servers in this order. Each one stops its own virtual machines, containers and array. If the power returns, the rest stays on.</p>
      {on && s.watch && <Note>{s.watch}.</Note>}
      {s.gaps.length > 0 && <Note tone="bad">A power cut wouldn't shut these down for certain: {s.gaps.join(', ')}. Check their shutdown access.</Note>}
      {s.ups.length === 0 && !on && <Note>No connected server reports a UPS. Set one up in Unraid or Procyon first.</Note>}
      {(s.ups.length > 0 || on) && (
        <form onSubmit={form(() => store(true))}>
          <Select label="UPS" value={a.system + '|' + a.ups} change={v => { const [system, ...ups] = v.split('|'); setA({ ...a, system, ups: ups.join('|') }) }}>
            {!s.ups.some(u => u.system === a.system && u.reading.id === a.ups) && <option value={a.system + '|' + a.ups}>Not found right now</option>}
            {s.ups.map(u => <option key={u.system + u.reading.id} value={u.system + '|' + u.reading.id}>{u.reading.name || 'UPS'} on {u.systemName}</option>)}
          </Select>
          <p>Start as soon as one of these is true:</p>
          <div className="shutdown-levels">
            {number('charge', 'Battery at or below (%)', 'From 5 to 95', 5, 95)}
            {number('after', 'Minutes on battery', '0 to ignore', 0, 240)}
            {number('minutes', 'Minutes of runtime left', '0 to ignore', 0, 240)}
          </div>
          <p className="m">Some servers show a full battery when the UPS doesn't report its charge, so keep a limit on the minutes too.</p>
          {host && <label className="check"><input type="checkbox" checked={a.host} onChange={() => setA({ ...a, host: !a.host })} />Shut down {host.name} as well, as the last one</label>}
          {host && !a.host && <p className="m">{host.name} runs this controller and stays on until its own UPS limit. Make sure that it has one.</p>}
          <p className="m">Keep each server's own UPS shutdown on as a fallback, set lower than this. The network switch needs battery power too.</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row">
            <Button type="submit" look={on ? undefined : 'main'} disabled={busy}>{busy ? 'Checking every server…' : on ? 'Save' : 'Turn on'}</Button>
            {on && <Button disabled={busy} onClick={() => run(() => store(false))}>Turn off</Button>}
          </div>
        </form>
      )}
    </Card>
  )
}
