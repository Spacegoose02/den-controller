import { Fragment, memo, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { api, type System } from '../api'
import type { Page } from '../extend'
import { logPath } from '../LogLink'
import { Button, Card, Field, Note, Tag, useAction } from '../ui'
import './Logs.css'

export const page: Page = { id: 'logs', name: 'Logs', icon: 'log', order: 40, Component: Logs }

type Source = { id: string; name: string; group?: string }
type Line = { at?: string; level?: 'warn' | 'err'; text: string }
type LogPage = { lines: Line[]; notes: string[]; hidden: number; searched: number }

const kinds: Record<string, string> = { container: 'Containers', app: 'Apps', vm: 'Virtual machines', lxc: 'Linux containers', game: 'Game servers' }
const every = 5000
const time = new Intl.DateTimeFormat([], { dateStyle: 'medium', timeStyle: 'medium' })
const at = (s: string) => { const d = new Date(s); return isNaN(d.getTime()) ? s : time.format(d) }
const plural = (n: number, one: string) => `${n.toLocaleString()} ${one}${n === 1 ? '' : 's'}`
const sentence = (s: string) => s[0].toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? '' : '.')
const part = (s = '') => { try { return decodeURIComponent(s) } catch { return '' } }

function Logs({ path }: { path: string[] }) {
  const [list, setList] = useState<System[]>()
  const { error, run } = useAction()
  const waiting = !list || list.some(s => s.status.state === 'checking')
  useEffect(() => {
    const load = (background: boolean) => run(async () => setList((await api<System[]>('GET', '/systems', undefined, background)).filter(s => s.logs)))
    if (!list) void load(false)
    if (!waiting) return
    const t = setInterval(() => { if (!document.hidden) void load(true) }, 2000)
    return () => clearInterval(t)
  }, [waiting]) // eslint-disable-line
  const s = list?.find(x => x.id === part(path[1])) ?? list?.[0]
  return (
    <>
      <div className="head"><div><h1>Logs</h1><p>What your servers and containers are writing down</p></div></div>
      {error && <Note tone="bad">{error}</Note>}
      {!list && !error && <p className="onbg">Loading…</p>}
      {list && !s && <Card title="No logs yet"><p>Connect a system first. Its logs then show up here.</p><a className="btn main" href="#//add">Add a system</a></Card>}
      {list && s && <Viewer list={list} s={s} guest={s.id === part(path[1]) ? part(path[2]) : ''} wanted={s.id === part(path[1]) ? part(path[3]) : ''} />}
    </>
  )
}

function Pick({ label, value, change, children }: { label: string; value: string; change: (v: string) => void; children: ReactNode }) {
  const id = useId()
  return <div className="field"><label htmlFor={id}>{label}</label><select id={id} value={value} onChange={e => change(e.target.value)}>{children}</select></div>
}

const go = (...to: Parameters<typeof logPath>) => { location.hash = logPath(...to) }

function Viewer({ list, s, guest, wanted }: { list: System[]; s: System; guest: string; wanted: string }) {
  const [found, setFound] = useState<{ of: string; items: Source[]; notes: string[] }>()
  const [level, setLevel] = useState('')
  const [lines, setLines] = useState('200')
  const [typed, setTyped] = useState('')
  const [text, setText] = useState('')
  const [live, setLive] = useState(true)
  const [again, setAgain] = useState(0)
  const [log, setLog] = useState<{ of: string; page: LogPage }>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const of = s.id + ' ' + guest
  useEffect(() => {
    let stop = false
    setError('')
    api<{ items: Source[]; notes: string[] }>('GET', `/systems/${s.id}/logs?` + new URLSearchParams({ guest })).then(
      x => { if (!stop) setFound({ of, ...x }) },
      e => { if (!stop) setError((e as Error).message) })
    return () => { stop = true }
  }, [of, again]) // eslint-disable-line

  useEffect(() => {
    const t = setTimeout(() => setText(typed.trim()), 400)
    return () => clearTimeout(t)
  }, [typed])

  // Never show the list or the lines of what was picked before.
  const sources = found?.of === of ? found : undefined
  const source = sources?.items.find(x => x.id === wanted)?.id ?? sources?.items[0]?.id ?? ''
  const what = of + ' ' + source
  useEffect(() => {
    if (!source) return
    let stop = false
    let t: ReturnType<typeof setTimeout>
    const load = async (background: boolean) => {
      if (!background) setBusy(true)
      if (!background || !document.hidden) {
        try {
          const page = await api<LogPage>('GET', `/systems/${s.id}/log?` + new URLSearchParams({ source, lines, level, text }), undefined, background)
          if (stop) return
          setLog({ of: what, page })
          setError('')
        } catch (e) {
          if (stop) return
          setError((e as Error).message)
        }
        setBusy(false)
      }
      if (live) t = setTimeout(() => void load(true), every)
    }
    void load(false)
    return () => { stop = true; clearTimeout(t) }
  }, [what, lines, level, text, live, again]) // eslint-disable-line

  const guests = (s.status.data?.guests ?? []).filter(g => s.logs!.includes(g.kind)).sort((a, b) => a.name.localeCompare(b.name))
  const name = guest ? guests.find(g => g.id === guest)?.name ?? 'No longer listed' : s.name
  const page = log?.of === what ? log.page : undefined
  const filtered = !!(level || text)
  const groups = [...new Set(sources?.items.map(x => x.group ?? ''))]
  const file = () => page!.lines.map(l => (l.at ? l.at + ' ' : '') + l.text).join('\n') + '\n'

  return (
    <>
      <Card title="Choose a log">
        <div className="logs-pick">
          <Pick label="System" value={s.id} change={v => go(v)}>{list.map(x => <option key={x.id} value={x.id}>{x.name}</option>)}</Pick>
          <Pick label="Logs of" value={guest} change={v => go(s.id, v)}>
            <option value="">The server itself</option>
            {guest && !guests.some(g => g.id === guest) && <option value={guest}>{name}</option>}
            {Object.entries(kinds).map(([k, title]) => {
              const of = guests.filter(g => g.kind === k)
              return of.length > 0 && <optgroup key={k} label={title}>{of.map(g => <option key={g.id} value={g.id}>{g.name}</option>)}</optgroup>
            })}
          </Pick>
          {(sources?.items.length ?? 0) > 1 && (
            <Pick label="Log" value={source} change={v => go(s.id, guest, v)}>
              {groups.map(g => {
                const o = sources!.items.filter(x => (x.group ?? '') === g).map(x => <option key={x.id} value={x.id}>{x.name}</option>)
                return g ? <optgroup key={g} label={g}>{o}</optgroup> : <Fragment key="">{o}</Fragment>
              })}
            </Pick>
          )}
          <Pick label="Show" value={level} change={setLevel}>
            <option value="">Every line</option><option value="warn">Warnings and errors</option><option value="err">Only errors</option>
          </Pick>
          <Pick label="How many" value={lines} change={setLines}>
            {['200', '500', '2000'].map(n => <option key={n} value={n}>Newest {(+n).toLocaleString()}</option>)}
          </Pick>
          <Field label="Search" type="search" value={typed} onChange={e => setTyped(e.target.value)} placeholder="Text to find" maxLength={200} autoCapitalize="none" autoComplete="off" spellCheck={false} />
        </div>
        {sources?.notes.map(n => <Note key={n}>{n}</Note>)}
        {page?.notes.map(n => <Note key={n}>{n}</Note>)}
      </Card>
      {error && <Note tone="bad">{sentence(error)}{page && ' The lines below may be out of date.'}</Note>}
      {!page && !error && <p className="onbg">{sources && !source ? 'There is nothing to read here.' : 'Loading…'}</p>}
      {!page && error && <div className="row"><Button icon="sync" onClick={() => setAgain(again + 1)}>Try again</Button></div>}
      {page && (
        <Card title={name} side={plural(page.lines.length, filtered ? 'match' : 'line').replace('matchs', 'matches')} className="flush">
          <div className="pad">
            <div className="lr wrap">
              <div className="row">
                <label className="check"><input type="checkbox" checked={live} onChange={e => setLive(e.target.checked)} />Follow live</label>
                {!live && <Button icon="sync" disabled={busy} onClick={() => setAgain(again + 1)}>Read again</Button>}
              </div>
              <Export name={`${s.name} ${name === s.name ? source : name}`} text={file} />
            </div>
          </div>
          {page.lines.length > 0
            ? <Lines key={what} lines={page.lines} find={text} busy={busy} label={'Log of ' + name} />
            : <div className="pad"><p>{!filtered ? 'This log is empty.' : page.searched ? `Nothing matches in the newest ${plural(page.searched, 'line')}.` : 'Nothing matches.'}</p></div>}
          <div className="pad">
            {page.hidden > 0 && <Tag tone="info" icon="key">{plural(page.hidden, 'value')} hidden</Tag>}
            <p className="m">Passwords, tokens and codes are hidden where they can be recognized. One can still slip through, so read a log before you share it.</p>
          </div>
        </Card>
      )}
    </>
  )
}

function Export({ name, text }: { name: string; text: () => string }) {
  const [copied, setCopied] = useState(false)
  const { error, run } = useAction()
  const save = () => {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([text()], { type: 'text/plain' }))
    a.download = name.replace(/[^\w.-]+/g, '-') + '.log'
    a.click()
    setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }
  // The clipboard needs https.
  const copy = () => run(async () => {
    try { await navigator.clipboard.writeText(text()) } catch { throw new Error("The browser didn't allow copying.") }
    setCopied(true)
    setTimeout(() => setCopied(false), 2000)
  })
  return (
    <div className="row">
      {isSecureContext && <Button onClick={copy}>{copied ? 'Copied' : 'Copy'}</Button>}
      <Button onClick={save}>Download</Button>
      {error && <Note tone="bad">{error}</Note>}
    </div>
  )
}

const Lines = memo(function Lines({ lines, find, busy, label }: { lines: Line[]; find: string; busy: boolean; label: string }) {
  const box = useRef<HTMLDivElement>(null)
  const atEnd = useRef(true)
  // Stay at the newest line, unless you scrolled up to read something.
  useLayoutEffect(() => { if (atEnd.current) box.current!.scrollTop = box.current!.scrollHeight }, [lines])
  return (
    <div ref={box} className={'logs-lines' + (busy ? ' logs-busy' : '')} role="region" aria-label={label} tabIndex={0}
      onScroll={e => { const b = e.currentTarget; atEnd.current = b.scrollHeight - b.scrollTop - b.clientHeight < 40 }}>
      {lines.map((l, i) => (
        <p key={i} className={l.level}>
          {l.at && <time dateTime={l.at}>{at(l.at)}</time>}
          {l.level && <Tag tone={l.level === 'err' ? 'bad' : 'warn'}>{l.level === 'err' ? 'Error' : 'Warning'}</Tag>}
          <Found text={l.text} find={find} />
        </p>
      ))}
    </div>
  )
})

function Found({ text, find }: { text: string; find: string }) {
  if (!find) return text
  const parts = text.split(new RegExp(`(${find.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})`, 'gi'))
  return parts.map((p, i) => i % 2 ? <mark key={i}>{p}</mark> : p)
}
