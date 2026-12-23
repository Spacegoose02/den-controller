import { useEffect, useId, useRef, useState, type ButtonHTMLAttributes, type FormEvent, type InputHTMLAttributes, type ReactNode } from 'react'
import type { State } from './api'

const paths = {
  ok: 'M5 13l4 4L19 7',
  warn: 'M12 4l9 16H3zM12 10v4M12 17h.01',
  bad: 'M6 6l12 12M18 6L6 18',
  info: 'M12 3a9 9 0 100 18 9 9 0 000-18M12 11v5M12 8h.01',
  idle: 'M9 6v12M15 6v12',
  stopped: 'M7 7h10v10H7z',
  up: 'M12 20V5M5 12l7-7 7 7',
  more: 'M4 6h16M4 12h16M4 18h16',
  down: 'M12 4v15M5 12l7 7 7-7',
  play: 'M8 5l11 7-11 7z',
  grid: 'M4 4h7v9H4zM14 4h6v5h-6zM14 12h6v8h-6zM4 16h7v4H4z',
  server: 'M4 4h16v6H4zM4 14h16v6H4zM8 7h.01M8 17h.01',
  log: 'M5 6h14M5 12h14M5 18h9',
  gear: 'M12 9a3 3 0 100 6 3 3 0 000-6M12 3v3M12 18v3M3 12h3M18 12h3M5.600 5.600l2.100 2.100M16.300 16.300l2.100 2.100M5.600 18.400l2.100-2.100M16.300 7.700l2.100-2.100',
  brush: 'M4 20c3 0 5-1 5-4l8.500-11.500a1.800 1.800 0 012.600 2.500L11 15.500M9 16c-3-1-5 1-5 4',
  chat: 'M4 5h16v11H11l-5 4v-4H4zM8 9h8M8 12h5',
  key: 'M8 11a4 4 0 100 8 4 4 0 000-8M11 12l8-8M16 7l3 3',
  plus: 'M12 5v14M5 12h14',
  back: 'M15 5l-7 7 7 7',
  out: 'M10 4H5v16h5M14 8l4 4-4 4M18 12H9',
  bulb: 'M9 18h6M10 21h4M12 3a6 6 0 00-3.500 10.900V16h7v-2.100A6 6 0 0012 3',
  sync: 'M20 11a8 8 0 00-14-4L4 9M4 4v5h5M4 13a8 8 0 0014 4l2-2M20 20v-5h-5',
}
export type IconName = keyof typeof paths
export const Icon = ({ name }: { name: IconName | { path: string } }) => (
  <svg className="i" viewBox="0 0 24 24" aria-hidden="true"><path d={typeof name === 'string' ? paths[name] : name.path} /></svg>
)

type Tone = 'ok' | 'warn' | 'bad' | 'info' | 'idle'
export const Tag = ({ tone, icon, children }: { tone: Tone; icon?: IconName; children: ReactNode }) => (
  <span className={'st ' + tone}><Icon name={icon ?? tone} />{children}</span>
)

const states: Record<State, [Tone, string, IconName?]> = {
  checking: ['info', 'Checking', 'sync'],
  ok: ['ok', 'Healthy'],
  warn: ['warn', 'Needs a look'],
  bad: ['bad', 'Problem'],
  down: ['bad', "Can't reach it"],
  auth: ['bad', 'Credential refused', 'key'],
  cert: ['bad', 'Certificate changed', 'warn'],
}
export const StateTag = ({ state }: { state: State }) => {
  const [tone, word, icon] = states[state] ?? states.bad
  return <Tag tone={tone} icon={icon}>{word}</Tag>
}

type Btn = ButtonHTMLAttributes<HTMLButtonElement> & { look?: 'main' | 'danger' | 'quiet'; icon?: IconName | { path: string } }
export const Button = ({ look, icon, children, className, type = 'button', ...p }: Btn) => (
  <button type={type} className={['btn', look, className].filter(Boolean).join(' ')} {...p}>
    {(icon || look === 'danger') && <Icon name={icon ?? 'warn'} />}{children}
  </button>
)

export function Field({ label, help, ...p }: { label: string; help?: ReactNode } & InputHTMLAttributes<HTMLInputElement>) {
  const id = useId()
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input id={id} aria-describedby={help ? id + 'h' : undefined} {...p} />
      {help && <small id={id + 'h'}>{help}</small>}
    </div>
  )
}

export const Card = ({ title, side, children, className = '' }: { title: ReactNode; side?: ReactNode; children: ReactNode; className?: string }) => (
  <section className={'card ' + className}>
    <header><h2>{title}</h2>{side && <span>{side}</span>}</header>
    <div>{children}</div>
  </section>
)

export const Note = ({ tone = 'info', children }: { tone?: Tone; children: ReactNode }) => (
  <div className={'note ' + tone} role={tone === 'bad' ? 'alert' : undefined}><Icon name={tone} /><div>{children}</div></div>
)

/** Runs an action from a button or form, keeping its busy state and error. */
export function useAction() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (f: () => Promise<unknown>) => {
    setBusy(true)
    setError('')
    try {
      await f()
      return true
    } catch (e) {
      if ((e as { code?: string }).code !== 'cancelled') setError((e as Error).message)
      return false
    } finally {
      setBusy(false)
    }
  }
  const form = (f: () => Promise<unknown>) => (e: FormEvent) => { e.preventDefault(); if (!busy) void run(f) }
  return { busy, error, run, form, clear: () => setError('') }
}

export function Dialog({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  useEffect(() => {
    const d = ref.current!
    if (!d.open) d.showModal()
    return () => d.close()
  }, [])
  return (
    <dialog ref={ref} aria-labelledby={id} onCancel={e => { e.preventDefault(); onClose() }}>
      <h2 id={id}>{title}</h2>
      {children}
    </dialog>
  )
}

/** A full meter is a warning, unless `level` says what it means. */
export const Meter = ({ label, value, text, level }: { label: string; value: number; text?: string; level?: '' | 'high' | 'full' }) => (
  <div className="metric">
    <div className="lr"><span>{label}</span><span className="num">{value < 0 ? 'unknown' : text ?? Math.round(value) + '%'}</span></div>
    <div className="meter" role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={value < 0 ? undefined : Math.round(value)}>
      <i className={level ?? (value >= 95 ? 'full' : value >= 90 ? 'high' : '')} style={{ width: Math.max(0, Math.min(100, value)) + '%' }} />
    </div>
  </div>
)

export function bytes(n: number) {
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let i = 0
  while (n >= 1000 && i < u.length - 1) { n /= 1000; i++ }
  return (n >= 100 || i === 0 ? n.toFixed(0) : n.toFixed(1)) + ' ' + u[i]
}
export const when = (t: number) => new Date(t * 1000).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' })
export function ago(t: number, now = Date.now()) {
  const s = Math.max(0, now / 1000 - t)
  if (s < 60) return 'just now'
  if (s < 3600) return `${Math.floor(s / 60)} min ago`
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`
  return when(t)
}
export function uptime(s: number) {
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600)
  return d ? `${d} d ${h} h` : h ? `${h} h` : `${Math.floor(s / 60)} min`
}
