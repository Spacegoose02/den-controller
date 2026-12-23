export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string) {
    super(message)
  }
}

let onSignedOut = () => {}
let askConfirm: () => Promise<boolean> = async () => false
let askVault: (first: boolean) => Promise<boolean> = async () => false
export const hooks = {
  signedOut: (f: () => void) => { onSignedOut = f },
  confirm: (f: () => Promise<boolean>) => { askConfirm = f },
  vault: (f: (first: boolean) => Promise<boolean>) => { askVault = f },
}

async function send(method: string, path: string, body?: unknown, background = false) {
  let res: Response
  try {
    res = await fetch('/api' + path, {
      method,
      headers: {
        'X-Den': '1',
        ...(body !== undefined && { 'Content-Type': 'application/json' }),
        // The page's own refreshes must not keep an unattended session alive.
        ...(background && { 'X-Den-Background': '1' }),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
  } catch {
    throw new ApiError(0, 'offline', "The controller can't be reached. Check your network or VPN.")
  }
  const data = await res.json().catch(() => null)
  if (!res.ok) throw new ApiError(res.status, data?.code ?? 'server', data?.error ?? `The controller answered with HTTP ${res.status}`)
  return data
}

/** Calls the API. When it wants proof that it's still you, or the vault's passphrase, asks and tries again. */
export async function api<T = unknown>(method: string, path: string, body?: unknown, background = false): Promise<T> {
  for (const asked = new Set<string>(); ;) {
    try {
      return await send(method, path, body, background)
    } catch (e) {
      if (!(e instanceof ApiError)) throw e
      if (e.code === 'sign_in') onSignedOut()
      const ask = background || asked.has(e.code) ? undefined
        : e.code === 'confirm' ? askConfirm
          : e.code === 'locked' || e.code === 'no_passphrase' ? () => askVault(e.code === 'no_passphrase')
            : undefined
      if (!ask) throw e
      asked.add(e.code)
      if (!await ask()) throw new ApiError(403, 'cancelled', 'Cancelled')
    }
  }
}

type Ceremony = { id: string; options: { publicKey: never } }

function passkeyProblem(e: unknown): never {
  if (e instanceof ApiError) throw e
  if (e instanceof DOMException && e.name === 'InvalidStateError') throw new Error('This device already has a passkey for the controller.')
  if (e instanceof DOMException && e.name === 'NotAllowedError') throw new Error('The passkey was cancelled or timed out.')
  throw new Error("This browser couldn't use a passkey.")
}

export async function createPasskey(name: string) {
  const c = await api<Ceremony>('POST', '/account/passkeys/begin', { name })
  try {
    const cred = (await navigator.credentials.create({
      publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(c.options.publicKey),
    })) as PublicKeyCredential
    return await api<{ recovery: string[] | null }>('POST', '/account/passkeys/finish?id=' + c.id, cred.toJSON())
  } catch (e) {
    passkeyProblem(e)
  }
}

export async function usePasskey(path: '/login' | '/confirm') {
  const c = await api<Ceremony>('POST', path + '/passkey/begin')
  try {
    const cred = (await navigator.credentials.get({
      publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(c.options.publicKey),
    })) as PublicKeyCredential
    await api('POST', path + '/passkey/finish?id=' + c.id, cred.toJSON())
  } catch (e) {
    passkeyProblem(e)
  }
}

export type Status = {
  needsSetup: boolean; signedIn: boolean; secure: boolean; passkeys: boolean; passkeyLogin: boolean
  passkeySetup?: boolean; name?: string; needsFactor?: boolean; version?: string
}
export type Node = { name: string; online: boolean; cpu: number; memory: number; uptime: number; temp: number; note?: string }
export type Action = 'start' | 'stop' | 'restart' | 'update' | 'cancel' | 'identify'
export type Job = { guest: string; name: string; action: Action; error?: string; waiting?: boolean }
export type Guest = { id: string; actions?: Action[]; name: string; kind: string; node?: string; state: string; detail?: string; update?: boolean }
export type Store = { name: string; kind: string; node?: string; used: number; total: number; temp: number; state: string; detail?: string }
export type Supply = { name: string; level: number; waste?: boolean; state: string; detail?: string }
export type UPS = { id: string; name: string; state: 'online' | 'battery' | 'low' | 'off' | 'unknown'; charge: number; runtime: number; load: number; detail?: string }
export type Link = { name: string; kind: 'wan' | 'device' | 'network' | 'port' | 'wifi'; node?: string; state: string; detail?: string; in: number; out: number }
export type Snapshot = {
  supplies?: Supply[]
  version: string; summary: string
  nodes: Node[] | null; guests: Guest[] | null; stores: Store[] | null; ups: UPS[] | null; issues: { level: string; text: string }[] | null; notes?: string[]
  links?: Link[]
  array?: { state: 'started' | 'stopped' | 'other'; busy?: string }
}
export type State = 'checking' | 'ok' | 'warn' | 'bad' | 'down' | 'auth' | 'cert'
export type System = {
  id: string; kind: string; kindName: string; name: string; url: string; pinned: boolean; verified: boolean
  logs: string[] | null // the kinds of guest with logs of their own, or null when it has none at all
  updates: number; control: boolean; jobs?: Job[]
  status: { state: State; message?: string; checkedAt?: number; goodAt?: number; data?: Snapshot }
}
export type Update = {
  id: string; kind: 'os' | 'packages' | 'container' | 'app' | 'plugin'; name: string; from?: string; to?: string
  count?: number; security?: number; note?: string; can?: boolean
  packages?: { name: string; from?: string; to: string; security?: boolean }[]
}
export type SystemUpdates = {
  id: string; name: string; kindName: string; url: string; busy: boolean; error?: string; goodAt?: number; items: Update[]; notes: string[]; control: boolean; jobs?: Job[]; installNote?: string
}
export type CredentialField = { name: string; label: string; help: string; secret: boolean; optional?: boolean }
export type Kind = {
  id: string; name: string; example: string; setup: string[]; script?: string
  fields: CredentialField[]; control: { does?: string; setup: string[]; script?: string; fields: CredentialField[]; auto?: { text: string; fields: CredentialField[] } } | null
}
export type Cert = { fingerprint: string; subject: string; expires: number; trusted: boolean }
export type Account = {
  name: string; totp: boolean; recoveryLeft: number
  passkeys: { id: number; name: string; createdAt: number; usedAt: number }[]
  sessions: { id: number; agent: string; ip: string; createdAt: number; seenAt: number; current: boolean }[]
}
export type AuditEntry = { id: number; at: number; actor: string; ip: string; action: string; target: string; result: string; detail: string }
export type Suggestion = {
  id: string; system: string; systemId: string; guest: string; item: string; kind: string; action: Action
  reason: string; by: string; at: number; state: 'waiting' | 'approved' | 'dismissed' | 'expired'
}
export type Chat = {
  items: { role: 'user' | 'assistant' | 'tool' | 'suggestion' | 'error'; text: string }[]
  busy: boolean; suggestions: Suggestion[]
}
export type AISettings = {
  model: { provider: '' | 'claude' | 'compatible'; url: string; model: string; hasKey: boolean }
  apps: { id: string; name: string; suggest: boolean; madeAt: number; usedAt?: number }[]
}
