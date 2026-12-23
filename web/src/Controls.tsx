import { useEffect, useRef, useState, type ReactNode } from 'react'
import { api, type Action, type CredentialField, type Guest, type Kind, type System } from './api'
import { Script } from './Script'
import { Button, Card, Dialog, Field, Note, Tag, useAction, type IconName } from './ui'

type Words = { button: string; busy: string; icon: IconName }
type Item = Pick<Guest, 'name' | 'kind'>
const machine = (g: Item) => g.kind === 'vm' || g.kind === 'lxc'
export const words = (a: Action, g: Item): Words =>
  a === 'update' ? { button: 'Update', busy: 'Updating', icon: 'up' }
    : a === 'cancel' ? { button: 'Cancel job', busy: 'Cancelling', icon: 'bad' }
    : a === 'identify' ? { button: 'Find it', busy: 'Calling it', icon: 'bulb' }
    : g.kind === 'printer' && a === 'start' ? { button: 'Resume', busy: 'Resuming', icon: 'play' }
    : g.kind === 'printer' && a === 'stop' ? { button: 'Pause', busy: 'Pausing', icon: 'idle' }
    : a === 'start' ? { button: 'Start', busy: 'Starting', icon: 'play' }
    : a === 'restart' ? { button: 'Restart', busy: 'Restarting', icon: 'sync' }
      : machine(g) ? { button: 'Shut down', busy: 'Shutting down', icon: 'stopped' }
        : { button: 'Stop', busy: 'Stopping', icon: 'stopped' }

/** What a guest is doing because of a button, or else its usual tag. */
export function JobTag({ s, g, children }: { s: System; g: Guest; children: ReactNode }) {
  const j = s.jobs?.find(j => j.guest === g.id && !j.error)
  return j ? <Tag tone="info" icon="sync">{j.waiting ? 'Waiting to update' : words(j.action, g).busy + '…'}</Tag> : children
}
export function JobError({ s, g }: { s: System; g: Guest }) {
  const j = s.jobs?.find(j => j.guest === g.id && j.error)
  return j ? <tr><td colSpan={5}><Note tone="bad">{g.name}: {words(j.action, g).button.toLowerCase()} didn't work. {j.error}</Note></td></tr> : null
}

/** The question before anything goes down. */
export function ConfirmAction({ action, item: g, busy, error, go, cancel }: { action: Action; item: Item; busy: boolean; error: string; go: () => void; cancel: () => void }) {
  const { button } = words(action, g)
  return (
    <Dialog title={action === 'cancel' ? 'Cancel this print job?' : `${button} ${g.name}?`} onClose={cancel}>
      <p>{action === 'cancel' ? `“${g.name}” leaves the queue. To print it later, send it again.`
        : g.kind === 'printer' ? 'New jobs wait in the queue until you resume it. A page that is printing may still finish.'
        : g.kind === 'game' ? `Ringtail stops the game server cleanly. Anyone playing on ${g.name} is disconnected${action === 'stop' ? '' : ' until it is back'}.`
        : action === 'stop'
        ? `Anything that uses ${g.name} stops working until you start it again.`
        : `Anything that uses ${g.name} stops working until it is back.`}</p>
      {machine(g) && <p>{g.kind === 'vm' ? 'The system inside is asked to shut down cleanly. ' : ''}If this controller runs inside it, you lose this page too.</p>}
      {error && <Note tone="bad">{error}</Note>}
      <div className="row"><Button look="danger" disabled={busy} onClick={go}>{button}</Button><Button onClick={cancel}>{action === 'cancel' ? 'Keep it' : 'Cancel'}</Button></div>
    </Dialog>
  )
}

export function GuestActions({ s, g, reload }: { s: System; g: Guest; reload: () => Promise<void> }) {
  const [ask, setAsk] = useState<Action>()
  const { busy, error, run, clear } = useAction()
  if (s.jobs?.some(j => j.guest === g.id && !j.error)) return null
  if (g.name.toLowerCase() === 'den-controller') return <span className="m">This controller</span>
  const go = async (action: Action) => {
    if (await run(async () => { await api('POST', `/systems/${s.id}/actions`, { guest: g.id, action }); await reload() })) setAsk(undefined)
  }
  return (
    <div className="acts">
      {g.actions?.map(a => {
        const { button, icon } = words(a, g)
        return (
          <Button key={a} icon={icon} disabled={busy} aria-label={`${button} ${g.name}`} title={button}
            onClick={() => { clear(); if (a === 'start' || a === 'identify') void go(a); else setAsk(a) }}><span>{button}</span></Button>
        )
      })}
      {error && !ask && <Note tone="bad">{error}</Note>}
      {ask && <ConfirmAction action={ask} item={g} busy={busy} error={error} go={() => go(ask)} cancel={() => setAsk(undefined)} />}
    </div>
  )
}

export const CredentialFields = ({ fields, values, change, keep }: { fields: CredentialField[]; values: Record<string, string>; change: (v: Record<string, string>) => void; keep?: boolean }) =>
  fields.map(f => (
    <Field key={f.name} label={f.label} help={keep ? 'Leave empty to keep the stored one' : f.help} type={f.secret ? 'password' : 'text'} autoComplete="off" data-1p-ignore spellCheck={false} autoCapitalize="none"
      value={values[f.name] ?? ''} onChange={e => change({ ...values, [f.name]: e.target.value })} required={!keep && !f.optional} />
  ))

/** Turns controls on or off for one system. With start set, the form is open and in view. */
export function Controls({ s, reload, start }: { s: System; reload: () => Promise<void>; start?: boolean }) {
  const [kind, setKind] = useState<Kind>()
  const [open, setOpen] = useState(false)
  const [byHand, setByHand] = useState(false)
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const { busy, error, run, form, clear } = useAction()
  useEffect(() => { void run(async () => setKind((await api<Kind[]>('GET', '/kinds')).find(k => k.id === s.kind))) }, [s.kind]) // eslint-disable-line
  const c = kind?.control
  const ref = useRef<HTMLFormElement>(null)
  useEffect(() => { if (start) setOpen(true) }, [start])
  useEffect(() => {
    if (!start || !open || !c) return
    ref.current?.scrollIntoView({ block: 'center' })
    ref.current?.querySelector('input')?.focus({ preventScroll: true })
  }, [start, open, c])
  if (!c) return error ? <Note tone="bad">{error}</Note> : null
  const secret = c.fields.some(f => f.secret)
  if (!c.does && !s.status.data?.guests?.length) return null
  const auto = byHand ? undefined : c.auto
  const close = () => { setOpen(false); setByHand(false); setSecrets({}); clear(); if (start) location.hash = '#//system/' + s.id }
  const save = async () => {
    if (auto) await api('POST', `/systems/${s.id}/control/auto`, { login: secrets })
    else await api('PUT', `/systems/${s.id}/control`, { secrets })
    await reload()
    close()
  }
  return (
    <Card title="Controls" side={s.control ? <Tag tone="ok">On</Tag> : 'Off'}>
      {!open && <>
        <p>{s.control
          ? `You can ${c.does ?? 'start, stop and restart things'} here. Each one is written to the activity log.`
          : c.does && !secret ? `Turn this on to ${c.does}. Your vault passphrase protects it.`
            : `${c.does ? c.does[0].toUpperCase() + c.does.slice(1) : 'Start, stop and restart what runs'} on ${s.name}. This needs a second credential, kept apart from the read-only one and locked with your vault passphrase.`}</p>
        {error && <Note tone="bad">{error}</Note>}
        <div className="row">
          <Button look={s.control ? undefined : 'main'} onClick={() => { clear(); setOpen(true) }}>{s.control ? c.auto ? 'Set up again' : secret ? 'Replace credential' : 'Change' : 'Turn on controls'}</Button>
          {s.control && <Button disabled={busy} onClick={() => run(async () => { await api('DELETE', `/systems/${s.id}/control`); await reload() })}>Turn off</Button>}
        </div>
      </>}
      {open && (
        <form ref={ref} onSubmit={form(save)}>
          {auto ? <>
            <p>{auto.text}</p>
            {s.url.startsWith('http://') && <Note tone="warn">This system is connected without encryption, so the password crosses your network in the clear.</Note>}
          </> : <ol>{c.setup.map(x => <li key={x}>{x}</li>)}</ol>}
          {!auto && c.script && <Script text={c.script} />}
          <CredentialFields fields={(auto ?? c).fields} values={secrets} change={setSecrets} />
          {!auto && secret && <p className="m">The controller refuses credentials that can do more than it needs.</p>}
          {error && <Note tone="bad">{error}</Note>}
          <div className="row"><Button type="submit" look="main" disabled={busy}>{busy ? auto ? 'Setting up…' : 'Checking…' : auto ? 'Set it up for me' : 'Turn on'}</Button>{c.auto && <Button disabled={busy} onClick={() => { clear(); setSecrets({}); setByHand(!byHand) }}>{auto ? 'Do it by hand' : 'Set it up for me instead'}</Button>}<Button onClick={close}>Cancel</Button></div>
        </form>
      )}
    </Card>
  )
}
