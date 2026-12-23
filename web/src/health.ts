import { useEffect, useState } from 'react'
import { api } from './api'

export type Level = 'bad' | 'warn' | 'ok'
export type Alert = {
  id: number; systemId: string; system: string; about: string; level: Level; text: string
  startedAt: number; endedAt?: number; snoozedUntil?: number
}
export type Alerts = { open: Alert[]; mutes: Record<string, number> }
export type Tell = 'all' | 'bad' | 'off'
export type Notify = {
  tell: Record<string, Tell>; downAfter: number; over: boolean; remind: boolean; private: boolean
  ntfyOn: boolean; ntfyUrl: string; ntfyTopic: string; hasToken: boolean; last: { at?: number; error?: string }
  devices: { id: number; name: string; createdAt: number; sentAt?: number; error?: string; mark: string }[]
  pushKey: string
}
export type Range = 'day' | 'week' | 'month' | 'year'
/** A point is time, average, lowest and highest. */
export type Point = [number, number, number, number]
export type Series = { metric: string; node: string; name: string; points: Point[] }
export type History = { from: number; to: number; step: number; list: Series[] }

/** Loads something now and again every so often, while the page is in view. */
export function useLoad<T>(path: string, seconds: number) {
  const [data, setData] = useState<T>()
  const [error, setError] = useState('')
  const [again, setAgain] = useState(0)
  useEffect(() => {
    let live = true
    const load = async (background: boolean) => {
      try {
        const d = await api<T>('GET', path, undefined, background)
        if (live) { setData(d); setError('') }
      } catch (e) {
        if (live) setError((e as Error).message)
      }
    }
    void load(again > 0)
    const t = setInterval(() => { if (!document.hidden) void load(true) }, seconds * 1000)
    return () => { live = false; clearInterval(t) }
  }, [path, seconds, again])
  return { data, error, reload: () => setAgain(n => n + 1) }
}

/** What this browser can do about notifications: null when it can, else why not. */
export function pushProblem() {
  if (!isSecureContext) return 'This browser takes notifications only over https with a certificate it trusts. Open the controller by its name instead, or use ntfy.'
  const phone = /iPhone|iPad/.test(navigator.userAgent)
  if (!('serviceWorker' in navigator) || !('PushManager' in window)) {
    return phone ? 'On an iPhone or iPad, first add the controller to your Home Screen from the Share menu. Then open it from there and come back to this page.'
      : "This browser can't take notifications. Use ntfy instead."
  }
  if (Notification.permission === 'denied') return "Notifications are blocked for this site. Allow them in the browser's site settings, then reload this page."
  return null
}

const bytes = (s: string) => Uint8Array.from(atob(s.replaceAll('-', '+').replaceAll('_', '/')), c => c.charCodeAt(0))

/** The mark of this browser's own entry in the device list, or "". */
export async function ownMark() {
  if (pushProblem()) return ''
  const sub = await (await navigator.serviceWorker.getRegistration('/'))?.pushManager.getSubscription()
  if (!sub) return ''
  const h = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(sub.endpoint))
  return [...new Uint8Array(h)].map(b => b.toString(16).padStart(2, '0')).join('')
}

export async function subscribe(pushKey: string, name: string) {
  // Ask first: some browsers show the question only right after a tap.
  if (await Notification.requestPermission() !== 'granted') throw new Error('The browser was not allowed to show notifications.')
  let sub: PushSubscription
  try {
    await navigator.serviceWorker.register('/sw.js')
    const reg = await navigator.serviceWorker.ready
    // One made for another key, as after a reinstall, no longer works.
    await (await reg.pushManager.getSubscription())?.unsubscribe()
    sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: bytes(pushKey) })
  } catch (e) {
    throw new Error(`The browser couldn't turn on notifications: ${(e as Error).message}`)
  }
  const { endpoint, keys } = sub.toJSON()
  await api('POST', '/health/devices', { name, subscription: { endpoint, keys } })
}

export async function unsubscribe() {
  await (await (await navigator.serviceWorker.getRegistration('/'))?.pushManager.getSubscription())?.unsubscribe()
}
