import { Fragment, useEffect, useState } from 'react'
import { api, ApiError, type Cert, type Guest, type Kind, type Node, type Store, type System, type UPS } from './api'
import { Controls, CredentialFields, GuestActions, JobError, JobTag } from './Controls'
import { sections } from './extend'
import { LogLink } from './LogLink'
import { Script } from './Script'
import { ago, Button, bytes, Card, Dialog, Field, Meter, Note, StateTag, Tag, uptime, useAction, when } from './ui'

export function Systems({ path }: { path: string[] }) {
  const [list, setList] = useState<System[]>()
  const [error, setError] = useState('')
  const load = async (background = true) => {
    try {
      setList(await api<System[]>('GET', '/systems', undefined, background))
      setError('')
    } catch (e) {
      setError((e as Error).message)
    }
  }
  useEffect(() => {
    void load(false)
    const t = setInterval(() => { if (!document.hidden) void load() }, 10_000)
    const f = () => { if (!document.hidden) void load() }
    document.addEventListener('visibilitychange', f)
    return () => { clearInterval(t); document.removeEventListener('visibilitychange', f) }
  }, [])

  // A new system or an action has news within seconds, so don't wait for the next round.
  const checking = !!list?.some(s => s.status.state === 'checking' || s.jobs?.some(j => !j.error))
  useEffect(() => {
    if (!checking) return
    const t = setInterval(() => { if (!document.hidden) void load() }, 1000)
    return () => clearInterval(t)
  }, [checking])

  const problem = error && <Note tone="bad">{error}{list && ' What you see below may be out of date.'}</Note>
  if (!list) return problem || <p className="onbg">Loading…</p>
  const [, view, id, part] = path
  if (view === 'add') return <SystemForm done={load} />
  const one = list.find(s => s.id === id)
  if (view === 'edit' && one) return <SystemForm key={one.id} old={one} done={load} />
  if (view === 'system' && one) return <>{problem}<Detail s={one} reload={load} controls={part === 'controls'} /></>

  const trouble = list.filter(s => !['ok', 'checking'].includes(s.status.state))
  return (
    <>
      <div className="head">
        <div>
          <h1>Systems</h1>
          <p>{list.length === 0 ? 'Nothing connected yet' : trouble.length ? `${trouble.length} of ${list.length} need attention` : `All ${list.length} are healthy`}</p>
        </div>
        {list.length > 0 && <a className="btn" href="#//add">Add a system</a>}
      </div>
      {problem}
      {list.length === 0 && (
        <Card title="Connect your first system">
          <p>Add a server, service or network device with a read-only credential, or a printer. The controller can only look, until you turn on controls for that system.</p>
          <a className="btn main" href="#//add">Add a system</a>
        </Card>
      )}
      <div className="grid">{list.map(s => <SystemCard key={s.id} s={s} />)}</div>
    </>
  )
}

// Some systems, such as printers, have no load to show.
const Load = ({ n }: { n: Node }) => n.cpu < 0 && n.memory < 0 ? <Tag tone="ok">Online</Tag> : <><Meter label="CPU" value={n.cpu} /><Meter label="Memory" value={n.memory} /></>

function SystemCard({ s }: { s: System }) {
  const d = s.status.data
  const issues = d?.issues ?? []
  const old = !!d && ['down', 'auth', 'cert'].includes(s.status.state)
  return (
    <Card title={<a href={'#//system/' + s.id}>{s.name}</a>} side={s.kindName}>
      <div className="lr wrap"><StateTag state={s.status.state} />{d?.summary && <span className="m">{d.summary}</span>}</div>
      {s.updates > 0 && <a href="#/updates"><Tag tone="info" icon="up">{s.updates === 1 ? '1 update' : s.updates + ' updates'}</Tag></a>}
      {s.status.message && <p>{s.status.message}</p>}
      {old && s.status.goodAt && <p className="m">Last seen {ago(s.status.goodAt)}</p>}
      {!old && d?.nodes?.filter(n => d.nodes!.length > 1 || !n.online || n.cpu >= 0 || n.memory >= 0).slice(0, 4).map(n => (
        <div key={n.name} className="nodebox">
          {d.nodes!.length > 1 && <b>{n.name}</b>}
          {n.online ? <Load n={n} /> : <Tag tone="bad">Offline</Tag>}
        </div>
      ))}
      {!old && issues.length > 0 && (
        <ul className="issues">
          {issues.slice(0, 3).map(i => <li key={i.text}><Tag tone={i.level === 'bad' ? 'bad' : 'warn'}>{i.text}</Tag></li>)}
          {issues.length > 3 && <li><a href={'#//system/' + s.id}>{issues.length - 3} more</a></li>}
        </ul>
      )}
    </Card>
  )
}

const kinds: Record<string, string> = { container: 'Containers', app: 'Apps', vm: 'Virtual machines', lxc: 'Linux containers', game: 'Game servers', printer: 'Printer', job: 'Print queue' }
const count = (g: Guest[]) => {
  if (g[0].kind === 'printer') return ''
  if (g[0].kind === 'job') return g.length === 1 ? '1 job' : g.length + ' jobs'
  const n = (state: string) => g.filter(x => x.state === state).length
  return `${n('running')} of ${g.length} running${n('problem') ? `, ${n('problem')} with a problem` : ''}`
}
const guestTag = (g: Guest) =>
  g.state === 'waiting' ? <Tag tone="idle">Waiting</Tag>
    : g.kind === 'job' && g.state === 'running' ? <Tag tone="info">Printing</Tag>
    : g.kind === 'job' && g.state === 'paused' ? <Tag tone="idle">On hold</Tag>
    : g.kind === 'printer' && g.state === 'running' ? <Tag tone="ok">Working</Tag>
    : g.kind === 'printer' && g.state === 'stopped' ? <Tag tone="idle">Paused</Tag>
    : g.state === 'running' ? <Tag tone="ok">Running</Tag>
    : g.state === 'problem' ? <Tag tone="bad">Problem</Tag>
      : g.state === 'paused' ? <Tag tone="idle">Paused</Tag>
        : <Tag tone="idle" icon="stopped">Stopped</Tag>
const storeTag = (s: Store) =>
  s.state === 'ok' ? <Tag tone="ok">OK</Tag> : s.state === 'warn' ? <Tag tone="warn">Warning</Tag> : s.state === 'bad' ? <Tag tone="bad">Problem</Tag> : <Tag tone="idle">Idle</Tag>

const upsTag = (u: UPS) =>
  u.state === 'online' ? <Tag tone="ok">On mains power</Tag>
    : u.state === 'battery' ? <Tag tone="bad">On battery</Tag>
      : u.state === 'low' ? <Tag tone="bad">Battery nearly empty</Tag>
        : u.state === 'off' ? <Tag tone="warn">Switched off</Tag>
          : <Tag tone="warn">Unknown</Tag>

function Detail({ s, reload, controls }: { s: System; reload: () => Promise<void>; controls: boolean }) {
  const [gone, setGone] = useState(false)
  const { busy, error, run } = useAction()
  const d = s.status.data
  const between = (from: number, to: number) =>
    sections.filter(x => x.order >= from && x.order < to && x.shows(s)).map((x, i) => <x.Component key={i} s={s} reload={reload} />)
  const many = (d?.nodes?.length ?? 0) > 1
  return (
    <>
      <div className="head">
        <div>
          <h1>{s.name}</h1>
          <p>{s.kindName}{d?.version && ' ' + d.version} at {s.url}</p>
        </div>
        <div className="row">
          <LogLink s={s} />
          <Button icon="sync" disabled={busy} onClick={() => run(async () => { await api('POST', `/systems/${s.id}/refresh`); await new Promise(r => setTimeout(r, 2000)); await reload() })}>Check now</Button>
          {!s.control && !!d?.guests?.length && <a className="btn" href={`#//system/${s.id}/controls`}>Turn on controls</a>}
          <a className="btn" href={'#//edit/' + s.id}>Change</a>
          <Button look="danger" onClick={() => setGone(true)}>Remove</Button>
        </div>
      </div>
      {error && <Note tone="bad">{error}</Note>}
      {!s.verified && <Note tone="warn">This system didn't say what its credential may do, so the controller can't promise that it is read-only.</Note>}
      {s.url.startsWith('http://') && s.kind !== 'printer' && <Note tone="warn">This system is connected without encryption, so its credential crosses your network in the clear.</Note>}
      <Card title="Status" side={s.status.checkedAt ? 'Checked ' + ago(s.status.checkedAt) : ''}>
        <div className="lr wrap"><StateTag state={s.status.state} />{d?.summary && <span className="m">{d.summary}</span>}</div>
        {s.status.message && <p>{s.status.message}</p>}
        {s.status.state === 'cert' && <p>If you renewed the certificate or reinstalled the system, open Change and accept the new one. If you didn't, find out why it changed before you do.</p>}
        {s.status.message && s.status.goodAt && <p className="m">Everything below was read {ago(s.status.goodAt)}.</p>}
        {!!d?.issues?.length && <ul className="issues">{d.issues.map(i => <li key={i.text}><Tag tone={i.level === 'bad' ? 'bad' : 'warn'}>{i.text}</Tag></li>)}</ul>}
      </Card>
      {d && <>
        {between(-Infinity, 1)}
        <div className="grid">
          {d.nodes?.map(n => (
            <Card key={n.name} title={n.name || s.name} side={n.uptime > 0 ? 'Up ' + uptime(n.uptime) : ''}>
              {n.online ? <><Load n={n} />{n.note && <p className="m">Memory: {n.note}</p>}</> : <Tag tone="bad">Offline</Tag>}
            </Card>
          ))}
          {d.ups?.map(u => (
            <Card key={u.id} title={u.name} side={upsTag(u)}>
              <div className="lr"><span>Battery</span><span className="num">{u.charge < 0 ? 'unknown' : Math.round(u.charge) + '%'}</span></div>
              <div className="lr"><span>Time left on battery</span><span className="num">{u.runtime > 0 ? uptime(u.runtime) : 'unknown'}</span></div>
              <Meter label="Load" value={u.load} />
            </Card>
          ))}
        </div>
        {Object.entries(kinds).map(([k, title]) => {
          const g = (d.guests ?? []).filter(x => x.kind === k).sort((a, b) => a.name.localeCompare(b.name))
          return g.length > 0 && (
            <Card key={k} title={title} side={count(g)} className="flush">
              <table>
                <thead><tr><th>Name</th>{many && <th>Node</th>}<th>State</th><th className="hide">Details</th>{(s.control || s.logs?.includes(k)) && <th className="r">Actions</th>}</tr></thead>
                <tbody>{g.map(x => (
                  <Fragment key={x.id}>
                    <tr>
                      <td><b>{x.name}</b>{x.update && <> <Tag tone="info">Update available</Tag></>}</td>
                      {many && <td>{x.node}</td>}<td><JobTag s={s} g={x}>{guestTag(x)}</JobTag></td><td className="hide m">{x.detail}</td>
                      {(s.control || s.logs?.includes(k)) && <td><div className="acts"><LogLink s={s} g={x} />{s.control && <GuestActions s={s} g={x} reload={reload} />}</div></td>}
                    </tr>
                    <JobError s={s} g={x} />
                  </Fragment>
                ))}</tbody>
              </table>
            </Card>
          )
        })}
        {between(1, 50)}
        <Controls s={s} reload={reload} start={controls} />
        {between(50, 100)}
        {!!d.stores?.length && (
          <Card title="Storage" className="flush">
            <table>
              <thead><tr><th>Name</th>{many && <th className="hide">Node</th>}<th>State</th><th>Used</th><th className="r hide">Temperature</th></tr></thead>
              <tbody>{d.stores.map(x => (
                <tr key={(x.node ?? '') + x.kind + x.name}>
                  <td><b>{x.name}</b>{x.detail && <div className="m">{x.detail}</div>}</td>
                  {many && <td className="hide">{x.node || 'Shared'}</td>}
                  <td>{storeTag(x)}</td>
                  <td>{x.total > 0 ? <Meter label={`${bytes(x.used)} of ${bytes(x.total)}`} value={x.used / x.total * 100} /> : <span className="m">Not shown</span>}</td>
                  <td className="r num hide">{x.temp > 0 ? x.temp + ' °C' : ''}</td>
                </tr>
              ))}</tbody>
            </table>
          </Card>
        )}
        {between(100, Infinity)}
      </>}
      {gone && (
        <Dialog title={`Remove ${s.name}?`} onClose={() => setGone(false)}>
          <p>The controller forgets this system and deletes its stored credentials. Nothing on the system itself changes. Delete the tokens there too if you no longer need them.</p>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row">
            <Button look="danger" disabled={busy} onClick={async () => { if (await run(() => api('DELETE', '/systems/' + s.id))) { location.hash = '#/'; await reload() } }}>Remove</Button>
            <Button onClick={() => setGone(false)}>Keep it</Button>
          </div>
        </Dialog>
      )}
    </>
  )
}

function SystemForm({ old, done }: { old?: System; done: () => Promise<void> }) {
  const [all, setAll] = useState<Kind[]>([])
  const [kind, setKind] = useState(old?.kind ?? 'procyon')
  const [name, setName] = useState(old?.name ?? '')
  const [url, setUrl] = useState(old?.url ?? '')
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const [cert, setCert] = useState<Cert>()
  const [question, setQuestion] = useState<'http' | 'unverified'>()
  const [agreed, setAgreed] = useState({ allowHttp: false, acceptUnverified: false })
  const { busy, error, run, form, clear } = useAction()
  useEffect(() => { void run(async () => setAll(await api('GET', '/kinds'))) }, []) // eslint-disable-line
  const k = all.find(x => x.id === kind)
  if (!k) return error ? <Note tone="bad">{error}</Note> : <p className="onbg">Loading…</p>

  const save = async (pin: string, more = agreed) => {
    try {
      const s = await api<System>(old ? 'PUT' : 'POST', '/systems' + (old ? '/' + old.id : ''), { kind, name, url, pin, secrets, ...more })
      await done()
      location.hash = '#//system/' + s.id
    } catch (e) {
      if (e instanceof ApiError && (e.code === 'http' || e.code === 'unverified')) setQuestion(e.code)
      else throw e
    }
  }
  const submit = async () => {
    setCert(undefined)
    setQuestion(undefined)
    const p = await api<{ url: string; cert?: Cert }>('POST', '/probe', { url })
    // Show an unknown certificate before anything secret is sent.
    if (p.cert && !p.cert.trusted) setCert(p.cert)
    else await save('')
  }
  const agree = (k: 'allowHttp' | 'acceptUnverified') => {
    const next = { ...agreed, [k]: true }
    setAgreed(next)
    setQuestion(undefined)
    void run(() => save(cert?.fingerprint ?? '', next))
  }
  return (
    <>
      <div className="head"><h1>{old ? 'Change ' + old.name : 'Add a system'}</h1></div>
      <div className="grid two">
        <Card title="Connection">
          <form onSubmit={form(submit)}>
            {!old && (
              <fieldset><legend>Type</legend><div className="row">
                {all.map(x => <label key={x.id} className="pick"><input type="radio" name="kind" checked={kind === x.id} onChange={() => { setKind(x.id); setSecrets({}); clear() }} />{x.name}</label>)}
              </div></fieldset>
            )}
            <Field label="Name" value={name} onChange={e => setName(e.target.value)} placeholder="Tower" maxLength={64} required />
            <Field label="Address" value={url} onChange={e => { setUrl(e.target.value); setAgreed({ allowHttp: false, acceptUnverified: false }) }} placeholder={k.example} autoCapitalize="none" spellCheck={false} required />
            {old?.control && url !== old.url && <Note>A new address turns off controls until you enter that credential again.</Note>}
            <CredentialFields key={kind} fields={k.fields} values={secrets} change={setSecrets} keep={!!old} />
            {error && <Note tone="bad">{error}</Note>}
            {k.control && k.fields.length > 0 && (old
              ? <Note>Only the read-only credential goes here. The one that can start, stop or change things goes under <a href={`#//system/${old.id}/controls`}>Controls</a>.</Note>
              : <p className="m">Start with a read-only credential. Once it is connected, you can turn on controls with a second one.</p>)}
            <div className="row"><Button type="submit" look="main" disabled={busy}>{busy ? 'Connecting…' : old ? 'Save' : 'Connect'}</Button><a className="btn" href={old ? '#//system/' + old.id : '#/'}>Cancel</a></div>
          </form>
        </Card>
        <Card title={k.fields.length ? `Make a read-only credential in ${k.name}` : 'Before you connect'}>
          <ol>{k.setup.map(x => <li key={x}>{x}</li>)}</ol>
          {k.script && <Script text={k.script} />}
          {k.fields.length > 0 && <p className="m">The controller refuses credentials that can change things. It stores this one encrypted, and never shows it again.</p>}
        </Card>
      </div>
      {cert && !question && (
        <Dialog title="Is this your system?" onClose={() => setCert(undefined)}>
          <p>Its certificate is self-made, which is normal at home. From now on, the controller will accept only this exact certificate.</p>
          <dl><dt>Issued to</dt><dd>{cert.subject || 'No name'}</dd><dt>Expires</dt><dd>{when(cert.expires)}</dd><dt>SHA-256 fingerprint</dt><dd><code>{cert.fingerprint.toUpperCase().match(/../g)!.join(':')}</code></dd></dl>
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button look="main" disabled={busy} onClick={() => run(() => save(cert.fingerprint))}>{busy ? 'Connecting…' : 'Accept and connect'}</Button><Button onClick={() => setCert(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
      {question && (
        <Dialog title={question === 'http' ? 'Connect without encryption?' : 'Connect without checking?'} onClose={() => setQuestion(undefined)}>
          <p>{question === 'http'
            ? "This address starts with http, so anyone on your network could read the credential. Use https if the system offers it."
            : "The system didn't say what this credential may do. Continue only if you're sure you made it read-only."}</p>
          <div className="row"><Button look="danger" onClick={() => agree(question === 'http' ? 'allowHttp' : 'acceptUnverified')}>Connect anyway</Button><Button onClick={() => setQuestion(undefined)}>Cancel</Button></div>
        </Dialog>
      )}
    </>
  )
}
