import { api, type Guest, type System } from '../api'
import type { BoardCard } from '../extend'
import { Button, Icon, useAction } from '../ui'

const words: Partial<Record<System['status']['state'], string>> = { down: "Can't reach it", auth: 'Credential refused', cert: 'Certificate changed' }
type Need = { s: System; bad: boolean; text: string; guest?: Guest; more?: string }

function needs(list: System[]): Need[] {
  const out = list.flatMap((s): Need[] => {
    const word = words[s.status.state]
    if (word) return [{ s, bad: true, text: `${s.name}: ${word.toLowerCase()}`, more: s.status.message }]
    const issues = s.status.data?.issues ?? []
    if (!issues.length && ['warn', 'bad'].includes(s.status.state)) return [{ s, bad: s.status.state === 'bad', text: `${s.name} needs a look` }]
    return issues.map(i => ({
      s, bad: i.level === 'bad', text: i.text,
      // An issue about something that can be started names it.
      guest: s.control ? s.status.data!.guests?.find(g => g.actions?.includes('start') && i.text === g.name + ' crashed') : undefined,
    }))
  })
  return out.sort((a, b) => +b.bad - +a.bad)
}

export const card: BoardCard = {
  id: 'needs', name: 'Needs you', order: 0, w: 5, h: 4, start: true, Component: Needs,
  side: list => { const n = new Set(needs(list).map(x => x.s.id)).size; return n === 0 ? '' : n === 1 ? '1 system' : n + ' systems' },
}

function Needs({ list, reload }: { list: System[]; reload: () => Promise<void> }) {
  const all = needs(list)
  if (!all.length) return <p className="needs-none"><span className="st ok"><Icon name="ok" />Nothing right now</span></p>
  return <ul className="needs">{all.map(n => <One key={n.s.id + n.text} n={n} reload={reload} />)}</ul>
}

function One({ n: { s, bad, text, guest, more }, reload }: { n: Need; reload: () => Promise<void> }) {
  const { busy, error, run } = useAction()
  const going = guest && s.jobs?.some(j => j.guest === guest.id && !j.error)
  const start = () => run(async () => { await api('POST', `/systems/${s.id}/actions`, { guest: guest!.id, action: 'start' }); await reload() })
  return (
    <li>
      <span className={'st ' + (bad ? 'bad' : 'warn')}><Icon name={bad ? 'bad' : 'warn'} /></span>
      <div><b>{text}</b><div className="m">{error || more || s.name}</div></div>
      {going ? <span className="st info"><Icon name="sync" />Starting…</span>
        : guest ? <Button icon="play" disabled={busy} aria-label={`Start ${guest.name}`} onClick={start}>Start</Button>
          : <a className="btn" href={'#//system/' + s.id} aria-label={`Look at ${s.name}`}>Look</a>}
    </li>
  )
}
