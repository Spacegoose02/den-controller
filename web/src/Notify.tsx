import { useEffect, useState } from 'react'
import { api } from './api'
import { ownMark, pushProblem, subscribe, unsubscribe, useLoad, type Notify, type Tell } from './health'
import { ago, Button, Card, Field, Note, Tag, useAction } from './ui'

const topics: [string, string, string][] = [
  ['state', "A system can't be reached", 'Also a Proxmox node that is offline'],
  ['ups', 'UPS', 'On battery, nearly empty, overloaded, or needs a new battery'],
  ['disk', 'Disk health', 'SMART warnings, errors, and pools with a missing disk'],
  ['temp', 'High temperature', 'Disks and processors'],
  ['space', 'Storage nearly full', 'A warning at 90%, a problem at 95%'],
  ['guest', 'Apps, containers and VMs', 'Crashed or unhealthy'],
  ['load', 'High load', 'Processor or memory at 95% or more for 10 minutes. This is only ever a warning'],
  ['other', 'Everything else', 'Other problems that a system reports about itself'],
]

const device = () => {
  const a = navigator.userAgent
  const os = /Android/.test(a) ? 'Android phone' : /iPhone/.test(a) ? 'iPhone' : /iPad/.test(a) ? 'iPad' : /Windows/.test(a) ? 'Windows PC' : /Mac OS/.test(a) ? 'Mac' : /Linux/.test(a) ? 'Linux PC' : 'Browser'
  return matchMedia('(display-mode: standalone)').matches ? os + ' app' : os
}
const secret = () => 'den-' + [...crypto.getRandomValues(new Uint8Array(20))].map(b => 'abcdefghijkmnpqrstuvwxyz23456789'[b % 32]).join('')

export function NotifyForm() {
  const { data, error, reload } = useLoad<Notify>('/health/notify', 60)
  return (
    <>
      <div className="head"><div><h1>Notifications</h1><p>What reaches your phone, and how</p></div><a className="btn" href="#/health">Back to Health</a></div>
      {error && <Note tone="bad">{error}</Note>}
      {!data ? !error && <p className="onbg">Loading…</p> : <>
        <div className="grid two">
          <Devices n={data} reload={reload} />
          <Test n={data} reload={reload} />
        </div>
        <Form n={data} reload={reload} />
      </>}
    </>
  )
}

function Devices({ n, reload }: { n: Notify; reload: () => void }) {
  const [mark, setMark] = useState('')
  const [name, setName] = useState(device)
  const { busy, error, run, form } = useAction()
  useEffect(() => { ownMark().then(setMark, () => setMark('')) }, [n])
  const mine = n.devices.some(d => d.mark === mark)
  const why = pushProblem()
  return (
    <Card title="On your devices">
      <p>Alerts arrive through your browser's own notification service, even when the controller isn't open. They are encrypted, so that service can't read them.</p>
      {n.devices.length > 0 && <ul className="list">{n.devices.map(d => (
        <li key={d.id}>
          <div><b>{d.name}</b>{d.mark === mark && <> <Tag tone="ok">This device</Tag></>}
            <div className="m">{d.sentAt ? 'Last message ' + ago(d.sentAt) : 'No message yet'}</div>
            {d.error && <Tag tone="bad">{d.error}</Tag>}</div>
          <Button look="danger" disabled={busy} onClick={() => run(async () => { await api('DELETE', '/health/devices/' + d.id); if (d.mark === mark) await unsubscribe(); reload() })}>Remove</Button>
        </li>
      ))}</ul>}
      {error && <Note tone="bad">{error}</Note>}
      {mine ? null : why ? <Note>{why}</Note> : (
        <form onSubmit={form(async () => { await subscribe(n.pushKey, name); reload() })}>
          <Field label="Name of this device" value={name} maxLength={64} onChange={e => setName(e.target.value)} required />
          <Button type="submit" look="main" disabled={busy}>{busy ? 'Turning on…' : 'Turn on for this device'}</Button>
        </form>
      )}
    </Card>
  )
}

function Test({ n, reload }: { n: Notify; reload: () => void }) {
  const [sent, setSent] = useState(false)
  const { busy, error, run } = useAction()
  const some = n.devices.length > 0 || n.ntfyOn
  return (
    <Card title="Try it">
      <p>{some ? 'Send a test to every device, and to ntfy if it is on.' : 'Turn on a device or ntfy first.'}</p>
      {n.ntfyOn && n.last.at && !n.last.error && <p className="m">The last ntfy message went out {ago(n.last.at)}.</p>}
      {n.ntfyOn && n.last.error && <Note tone="bad">The last ntfy message failed: {n.last.error}</Note>}
      {error && <Note tone="bad">{error}</Note>}
      {sent && !error && <Note tone="ok">Sent. It should arrive within a few seconds. If it doesn't, check that the phone allows notifications from the browser.</Note>}
      <Button disabled={busy || !some} onClick={async () => { setSent(false); setSent(await run(() => api('POST', '/health/notify/test'))); reload() }}>{busy ? 'Sending…' : 'Send a test'}</Button>
      <p className="m">The controller can't tell you that its own server is down. Something outside your home would have to watch for that.</p>
    </Card>
  )
}

function Form({ n, reload }: { n: Notify; reload: () => void }) {
  const [v, setV] = useState(() => ({
    tell: n.tell, downAfter: n.downAfter, over: n.over, remind: n.remind, private: n.private,
    ntfyOn: n.ntfyOn, ntfyUrl: n.ntfyUrl || 'https://ntfy.sh', ntfyTopic: n.ntfyTopic, ntfyToken: '', dropToken: false,
  }))
  const [saved, setSaved] = useState(false)
  const { busy, error, form } = useAction()
  const set = (x: Partial<typeof v>) => { setSaved(false); setV({ ...v, ...x }) }
  const check = (k: 'over' | 'remind' | 'private' | 'ntfyOn' | 'dropToken', text: string) =>
    <label className="check"><input type="checkbox" checked={v[k]} onChange={e => set({ [k]: e.target.checked })} />{text}</label>
  return (
    <form className="health-form" onSubmit={form(async () => { await api('PUT', '/health/notify', v); set({ ntfyToken: '', dropToken: false }); setSaved(true); reload() })}>
      <div className="grid two">
        <Card title="What to tell you about">
          <ul className="list">{topics.map(([id, name, help]) => (
            <li key={id}><div><b id={'tell-' + id}>{name}</b><div className="m">{help}</div></div>
              <select aria-labelledby={'tell-' + id} value={v.tell[id]} onChange={e => set({ tell: { ...v.tell, [id]: e.target.value as Tell } })}>
                <option value="all">Everything</option>{id !== 'load' && <option value="bad">Problems only</option>}<option value="off">Nothing</option>
              </select></li>
          ))}</ul>
          <p className="m">The Health page always lists every alert.</p>
          <Field label="Minutes before a system counts as unreachable" type="number" min={1} max={60} value={v.downAfter} onChange={e => set({ downAfter: Number(e.target.value) })} required />
          {check('over', 'Tell me when a problem is over')}
          {check('remind', 'Remind me every day while a serious problem lasts')}
        </Card>
        <Card title="ntfy" side={n.ntfyOn ? <Tag tone="ok">On</Tag> : 'Off'}>
          <p>A second way, for a phone without the controller on it. Install the <a href="https://ntfy.sh" target="_blank" rel="noreferrer">ntfy app</a>, and subscribe to the same server and topic there.</p>
          {check('ntfyOn', 'Send alerts to ntfy')}
          {(v.ntfyOn || n.ntfyTopic) && <>
            <Field label="Server" value={v.ntfyUrl} onChange={e => set({ ntfyUrl: e.target.value })} autoCapitalize="none" spellCheck={false} required={v.ntfyOn} />
            <Field label="Topic" help="On a public server, anyone who knows the topic can read your alerts, so use one that nobody can guess." value={v.ntfyTopic} onChange={e => set({ ntfyTopic: e.target.value })} autoCapitalize="none" spellCheck={false} required={v.ntfyOn} />
            <Button onClick={() => set({ ntfyTopic: secret() })}>Make up a topic</Button>
            <Field label="Access token" help={n.hasToken ? 'One is stored. Leave this empty to keep it.' : 'Only if your server asks for one.'} type="password" autoComplete="off" value={v.ntfyToken} onChange={e => set({ ntfyToken: e.target.value })} />
            {n.hasToken && check('dropToken', 'Remove the stored token')}
            {v.ntfyUrl.startsWith('http://') && <Note tone="warn">Without https, others on your network could read these messages and the token.</Note>}
            {check('private', 'Leave out names and details')}
            <p className="m">The ntfy server can read what you send. With this on, a message only says that something needs a look.</p>
          </>}
        </Card>
      </div>
      {error && <Note tone="bad">{error}</Note>}
      {saved && <Note tone="ok">Saved.</Note>}
      <div className="row"><Button type="submit" look="main" disabled={busy}>Save</Button></div>
    </form>
  )
}
