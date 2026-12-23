import { useEffect, useState } from 'react'
import { api } from './api'
import { Button, Card, Field, Note, Tag, useAction } from './ui'

/** Asks for the vault passphrase, or for a new one the first time. */
export function PassphraseForm({ first, done, cancel }: { first: boolean; done: () => unknown; cancel?: () => void }) {
  const [pass, setPass] = useState('')
  const [again, setAgain] = useState('')
  const { busy, error, form } = useAction()
  const submit = async () => {
    if (first && pass !== again) throw new Error("The two passphrases don't match.")
    await (first ? api('POST', '/vault/passphrase', { old: '', new: pass }) : api('POST', '/vault/unlock', { passphrase: pass }))
    await done()
  }
  return (
    <form onSubmit={form(submit)}>
      <Field label="Vault passphrase" help={first && "At least 12 characters, and different from your password. It can't be recovered if you lose it."} type="password"
        autoComplete={first ? 'new-password' : 'off'} minLength={first ? 12 : undefined} value={pass} onChange={e => setPass(e.target.value)} required />
      {first && <Field label="Passphrase again" type="password" autoComplete="new-password" value={again} onChange={e => setAgain(e.target.value)} required />}
      {error && <Note tone="bad">{error}</Note>}
      <div className="row">
        <Button type="submit" look={cancel && 'main'} disabled={busy}>{first ? 'Set passphrase' : 'Unlock for 15 minutes'}</Button>
        {cancel && <Button onClick={cancel}>Cancel</Button>}
      </div>
    </form>
  )
}

export function Vault() {
  const [v, setV] = useState<{ hasPassphrase: boolean; unlocked: boolean; until?: number }>()
  const { busy, error, run } = useAction()
  const load = async () => setV(await api('GET', '/vault'))
  useEffect(() => { void run(load) }, []) // eslint-disable-line
  if (!v) return <Card title="Credential vault">{error ? <Note tone="bad">{error}</Note> : 'Loading…'}</Card>
  return (
    <Card title="Credential vault" side={v.hasPassphrase ? <Tag tone={v.unlocked ? 'warn' : 'ok'}>{v.unlocked ? 'Unlocked' : 'Locked'}</Tag> : 'Not set up'}>
      <p>Read-only credentials are always available, so monitoring works while you're away. The ones that can start and stop things need this passphrase.</p>
      {!v.unlocked && <PassphraseForm key={String(v.hasPassphrase)} first={!v.hasPassphrase} done={load} />}
      {v.unlocked && <><p>Locks again at {new Date(v.until! * 1000).toLocaleTimeString([], { timeStyle: 'short' })}.</p>{error && <Note tone="bad">{error}</Note>}<Button disabled={busy} onClick={() => run(async () => { await api('POST', '/vault/lock'); await load() })}>Lock now</Button></>}
    </Card>
  )
}
