import type { SystemUpdates, Update } from '../api'

export type Group = 'security' | 'system' | 'docker'
export type Item = { id: string; name: string; state: 'waiting' | 'running' | 'done' | 'skipped' | 'failed'; detail?: string; log?: string }
export type Run = {
  id: number; group: Group | 'restart'; title: string; actor: string; began: number; ended?: number; message?: string; items: Item[]
  state: 'running' | 'done' | 'failed' | 'stopped'
}
export type Server = {
  id: string; system: string; node?: string; name: string; kindName: string; host: boolean; carrier: boolean; online: boolean; ready: boolean
  error?: string; checkedAt?: number; report: { count: number; security?: string[]; remove?: string[]; restart: boolean; ceph?: boolean }
}
export type Access = { system: string; name: string; kindName: string; suggested: string; address?: string; fingerprint?: string; command?: string; ready: boolean; error?: string }
export type Timing = { on: boolean; days: number[]; time: string; restart: boolean; skip: string[]; last: number; due?: number }
export type Patch = { servers: Server[]; access: Access[]; schedule: { zone: string; groups: Record<Group, Timing> }; waiting: Group[]; active?: Run; runs: Run[] }

/** The server that an update of packages belongs to. */
export const serverOf = (p: Patch | undefined, s: SystemUpdates, u: Update) => {
  if (u.kind !== 'packages') return undefined
  const node = u.id.slice('packages/'.length)
  const all = p?.servers.filter(x => x.system === s.id) ?? []
  return all.find(x => x.node === node) ?? (all.length === 1 ? all[0] : undefined)
}
