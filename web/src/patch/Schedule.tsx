import { useState } from 'react'
import { api, type SystemUpdates } from '../api'
import { Button, Dialog, Field, Note, useAction } from '../ui'
import type { Group, Patch, Timing } from './types'

const days = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday']
const week = [1, 2, 3, 4, 5, 6, 0]

const clock = (t: string) => new Date('2026-01-01T' + t).toLocaleTimeString([], { timeStyle: 'short' })
export const says = (t: Timing) => !t.on ? 'Off'
  : (t.days.length === 7 ? 'Every day' : week.filter(d => t.days.includes(d)).map(d => days[d].slice(0, 3)).join(', ')) + ' at ' + clock(t.time)

const names: Record<Group, string> = { security: 'Security', system: 'System', docker: 'Docker' }

export function ScheduleDialog({ group, p, list, close, load }: { group: Group; p: Patch; list: SystemUpdates[]; close: () => void; load: () => Promise<void> }) {
  const [t, setT] = useState(p.schedule.groups[group])
  const { busy, error, run, form } = useAction()
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
  const docker = group === 'docker'
  const save = async (on: boolean) => {
    if (await run(async () => { await api('PUT', '/patch/schedule/' + group, { ...t, on, zone }); await load() })) close()
  }
  const flip = <T,>(l: T[], x: T) => l.includes(x) ? l.filter(y => y !== x) : [...l, x]
  // Containers are named, because their IDs change. Keep choices that aren't in the list now.
  const found = docker
    ? list.filter(s => s.control).flatMap(s => s.items.filter(u => u.can).map(u => ({ id: `${s.id}|${u.name}`, name: `${u.name} on ${s.name}` })))
    : p.servers.filter(s => s.ready).map(s => ({ id: s.id, name: s.name }))
  const kept = docker ? t.skip.filter(k => !found.some(f => f.id === k)).map(k => {
    const [id, ...n] = k.split('|')
    return { id: k, name: `${n.join('|')} on ${list.find(s => s.id === id)?.name ?? 'a removed system'}` }
  }) : []
  const picks = [...found, ...kept].sort((a, b) => a.name.localeCompare(b.name))
  return (
    <Dialog title={`${names[group]} schedule`} onClose={close}>
      <form onSubmit={form(() => save(true))}>
        <p>{docker ? 'Updates containers and apps by itself. A new version can change how an app works, so untick the ones that you want to update yourself, such as databases.'
          : group === 'security' ? 'Installs only security fixes, one server after another.' : 'Installs everything that waits on the servers, one after another.'}</p>
        <fieldset><legend>Days</legend><div className="patch-days">{week.map(d => (
          <label key={d} className="check"><input type="checkbox" checked={t.days.includes(d)} onChange={() => setT({ ...t, days: flip(t.days, d) })} />{days[d]}</label>
        ))}</div></fieldset>
        <Field label="Time" help={`In your time zone, ${zone.replace(/_/g, ' ')}`} type="time" value={t.time} onChange={e => setT({ ...t, time: e.target.value })} required />
        <fieldset><legend>{docker ? 'Update by itself' : 'Servers'}</legend>
          {picks.length === 0 && <p>{docker ? 'Nothing waits right now. New updates are included. You can leave one out while it is on this list.' : 'Set up access for a server first, under Server access.'}</p>}
          <div className="updates-picks">{picks.map(x => (
            <label key={x.id} className="check"><input type="checkbox" checked={!t.skip.includes(x.id)} onChange={() => setT({ ...t, skip: flip(t.skip, x.id) })} />{x.name}</label>
          ))}</div>
        </fieldset>
        {docker ? <Note>This needs the vault. If it's locked at that time, your phone gets an alert and the updates run as soon as you unlock it.</Note> : <>
          <label className="check"><input type="checkbox" checked={t.restart} onChange={e => setT({ ...t, restart: e.target.checked })} />Restart a server if its update needs it</label>
          {t.restart ? <Note tone="warn">Everything on that server stops for a few minutes, firewall and DNS included if they run there. The next server waits until it is back.</Note>
            : <p className="m">Without this, a new kernel waits until you restart the server yourself.</p>}
        </>}
        <p className="m">Nothing runs during a power cut or a shutdown. A run that can't begin within two hours waits for the next day.</p>
        {error && <Note tone="bad">{error}</Note>}
        <div className="row">
          <Button type="submit" look="main" disabled={busy || !t.days.length}>{t.on ? 'Save' : 'Turn on'}</Button>
          {t.on && <Button disabled={busy} onClick={() => save(false)}>Turn off</Button>}
          <Button onClick={close}>Cancel</Button>
        </div>
      </form>
    </Dialog>
  )
}
