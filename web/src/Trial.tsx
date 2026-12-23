import { useCallback, useEffect, useRef, useState } from 'react'
import { api, type System } from './api'
import { ago, Button, Card, Note, Tag, useAction } from './ui'

/** A change that the system takes back by itself, unless somebody keeps it in time. */
export type Trial = {
  ready: boolean // whether a change could be taken back
  open: { id: string; left: number; text: string } | null
  last: { id: string; result: string; at: number; text: string } | null
}

/** Reads what can be changed at a path of the system, and tries, keeps and undoes changes. */
export function useTrial<V extends Trial, C>(s: System, path: string) {
  const [v, setV] = useState<V>()
  const [ends, setEnds] = useState(0) // when the system takes the open change back
  const [doing, setDoing] = useState('')
  const { busy, error, run, clear } = useAction()
  const at = `/systems/${s.id}/${path}`
  const show = useCallback((x: V) => { setV(x); setEnds(x.open ? Date.now() + x.open.left * 1000 : 0) }, [])
  const quiet = useCallback(() => api<V>('GET', at, undefined, true).then(show, () => {}), [at, show])
  // With an open vault this shows right away. Otherwise wait for the button instead of asking for a passphrase.
  useEffect(() => { void quiet() }, [quiet])

  const open = () => run(async () => show(await api<V>('GET', at)))
  const send = async (change: C) => {
    setDoing('Making the change…')
    const ok = await run(async () => show(await api<V>('POST', at, change)))
    setDoing('')
    if (!ok) void quiet() // it may be open all the same
    return ok
  }
  const settle = async (what: 'keep' | 'undo') => {
    setDoing(what === 'keep' ? 'Keeping it…' : 'Putting the old settings back…')
    if (!await run(async () => show(await api<V>('POST', `${at}/${what}`, { id: v?.open?.id })))) void quiet()
    setDoing('')
  }
  return { v, ends, doing, busy, error, clear, quiet, open, send, settle }
}

/** How the last change ended, if nobody saw that. */
export function LastTrial({ v, word }: { v: Trial; word: string }) {
  const results: Record<string, string> = {
    expired: `Nobody kept the last change in time, so the ${word} took it back.`,
    restarted: `The ${word} restarted while a change was open, so it took the change back.`,
    damaged: `The ${word} couldn't take the last change back, because its saved settings were damaged. Check the settings below.`,
  }
  if (v.open || !v.last || !results[v.last.result] || Date.now() / 1000 - v.last.at > 86400) return null
  return <Note tone={v.last.result === 'damaged' ? 'bad' : 'warn'}>{results[v.last.result]}{v.last.text && ` It was: ${v.last.text}.`} <span className="m">{ago(v.last.at)}</span></Note>
}

/** The question that decides whether a change stays. */
export function OpenTrial({ open, ends, busy, doing, settle, look, word, where, all }: {
  open: { text: string }; ends: number; busy: boolean; doing: string; settle: (what: 'keep' | 'undo') => void; look: () => Promise<void>
  word: string // what the system is
  where: string // where else somebody could change its settings
  all: string // which settings an undo puts back
}) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => { const t = setInterval(() => setNow(Date.now()), 500); return () => clearInterval(t) }, [])
  // The rest of the page may be long, and there isn't much time.
  const top = useRef<HTMLDivElement>(null)
  useEffect(() => { void top.current?.scrollIntoView({ block: 'center' }) }, [])
  const left = Math.max(0, Math.ceil((ends - now) / 1000))
  const over = left === 0
  // The system needs a moment to load the old settings, so look until it is done.
  useEffect(() => {
    if (!over || busy) return
    const t = setInterval(() => void look(), 4000)
    return () => clearInterval(t)
  }, [over, busy, look])
  return (
    <div ref={top}>
      <Card title="Does everything still work?" side={over ? <Tag tone="info" icon="sync">Taking it back</Tag> : <Tag tone="warn" icon="idle">{left} s left</Tag>}>
        <p role="status">{open.text ? <b>{open.text}.</b> : `A change to the ${word} is open.`} {over ? `The time is up, so the ${word} puts the old settings back.` : 'Try the internet and the devices you care about. Open a new page to do so, because connections from before the change can keep working.'}</p>
        {!over && <p className="m">Do nothing, and the {word} takes the change back. Undoing puts back {all}, so anything else that was changed in {where} since then is lost too.</p>}
        {!over && <div className="row">
          <Button look="main" icon="ok" disabled={busy} onClick={() => settle('keep')}>Keep it</Button>
          <Button disabled={busy} onClick={() => settle('undo')}>Undo now</Button>
          {doing && <span className="m">{doing}</span>}
        </div>}
      </Card>
    </div>
  )
}
