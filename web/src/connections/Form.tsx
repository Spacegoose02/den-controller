import { useEffect, useId, useState } from 'react'
import { api, type System } from '../api'
import { Button, Card, Dialog, Field, Note, useAction } from '../ui'
import { usualPort, type Connection } from './types'

type HostKey = { key: string; fingerprint: string }
type How = 'keep' | 'made' | 'key' | 'password'

const keyFile = (k: string) => `/etc/ssh/ssh_host_${k.startsWith('ecdsa') ? 'ecdsa' : k.startsWith('ssh-rsa') ? 'rsa' : 'ed25519'}_key.pub`

export function ConnectionForm({ kind, old, done }: { kind: Connection['kind']; old?: Connection; done: () => Promise<void> }) {
  const ssh = kind === 'ssh'
  const [name, setName] = useState(old?.name ?? '')
  const [host, setHost] = useState(old?.host ?? '')
  const [port, setPort] = useState(String(old?.port ?? usualPort[kind]))
  const [user, setUser] = useState(old?.user ?? (ssh ? 'root' : ''))
  const [how, setHow] = useState<How>(old ? 'keep' : ssh ? 'made' : 'password')
  const [made, setMade] = useState<{ id: string; public: string }>()
  const [copied, setCopied] = useState(false)
  const [key, setKey] = useState('')
  const [passphrase, setPassphrase] = useState('')
  const [password, setPassword] = useState('')
  const [question, setQuestion] = useState<HostKey>()
  const [hosts, setHosts] = useState<string[]>([])
  const { busy, error, run, form, clear } = useAction()
  const ids = useId()
  useEffect(() => {
    // Offers the systems' addresses. The form works without them.
    api<System[]>('GET', '/systems').then(l => setHosts([...new Set(l.map(s => new URL(s.url).hostname.replace(/^\[|\]$/g, '')))]), () => {})
  }, [])

  const save = async (hostKey: string) => {
    const secret = how === 'made' ? { made: made!.id } : how === 'key' ? { key, passphrase } : how === 'password' ? { password } : {}
    await api(old ? 'PUT' : 'POST', '/connections' + (old ? '/' + old.id : ''), { kind, name, host, port: Number(port), user, hostKey, ...secret })
    await done()
  }
  const submit = async () => {
    if (how === 'made' && !made) throw new Error('Make the key first, and add it to the server.')
    if (!ssh) return save('')
    const k = await api<HostKey>('POST', '/connections/scan', { host, port: Number(port) })
    // Show an unknown host key before anything secret is sent.
    if (k.fingerprint === old?.fingerprint) await save(k.key)
    else setQuestion(k)
  }
  const choose = (h: How) => { setHow(h); clear() }
  const option = (h: How, label: string) => (
    <label key={h} className="pick"><input type="radio" name={ids + 'how'} checked={how === h} onChange={() => choose(h)} />{label}</label>
  )
  const moved = !!old && (host.trim() !== old.host || Number(port) !== old.port || user.trim() !== old.user)
  const changed = !!old && question && host.trim() === old.host && Number(port) === old.port
  return (
    <>
      <div className="head"><h1>{old ? 'Change ' + old.name : ssh ? 'Add an SSH connection' : 'Add an SMB connection'}</h1></div>
      <div className="grid two">
        <Card title="Connection">
          <form onSubmit={form(submit)}>
            <Field label="Name" value={name} onChange={e => setName(e.target.value)} placeholder="Tower" maxLength={64} required />
            <Field label="Server" value={host} onChange={e => setHost(e.target.value)} placeholder="192.168.1.10" list={ids + 'hosts'} autoCapitalize="none" autoComplete="off" spellCheck={false} required />
            <datalist id={ids + 'hosts'}>{hosts.map(h => <option key={h} value={h} />)}</datalist>
            <Field label="Port" type="number" min={1} max={65535} value={port} onChange={e => setPort(e.target.value)} required />
            <Field label="User" value={user} onChange={e => setUser(e.target.value)} autoCapitalize="none" autoComplete="off" data-1p-ignore spellCheck={false} maxLength={128} required
              help={ssh ? undefined : 'A user that exists on the server. For a Windows domain, write DOMAIN\\user.'} />
            {(ssh || old) && (
              <fieldset><legend>Sign in with</legend><div className="row">
                {old && option('keep', `The stored ${old.auth === 'key' ? 'key' : 'password'}`)}
                {ssh && option('made', 'A new key made here')}
                {ssh && option('key', 'My own private key')}
                {option('password', old && !ssh ? 'A new password' : 'A password')}
              </div></fieldset>
            )}
            {how === 'keep' && moved && <Note>The stored credential only goes to the server and user it was entered for, so choose another way to sign in.</Note>}
            {how === 'made' && (made
              ? <div className="field">
                  <label htmlFor={ids + 'pub'}>Add this line on the server, then connect</label>
                  <textarea id={ids + 'pub'} className="conn-key" readOnly rows={4} value={made.public} onFocus={e => e.target.select()} />
                  <small>{copied ? 'Copied. ' : ''}It works for 30 minutes unless you connect. The private half stays in the controller.</small>
                  <Button onClick={() => navigator.clipboard?.writeText(made.public).then(() => setCopied(true), () => {})}>Copy</Button>
                </div>
              : <Button disabled={busy} onClick={() => run(async () => setMade(await api('POST', '/connections/key')))}>Make a key</Button>)}
            {how === 'key' && <>
              <div className="field">
                <label htmlFor={ids + 'key'}>Private key</label>
                <textarea id={ids + 'key'} className="conn-key" rows={6} value={key} onChange={e => setKey(e.target.value)} placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" autoCapitalize="none" autoComplete="off" spellCheck={false} data-1p-ignore required />
              </div>
              <Field label="Its passphrase, if it has one" type="password" autoComplete="off" data-1p-ignore value={passphrase} onChange={e => setPassphrase(e.target.value)} />
            </>}
            {how === 'password' && <Field label="Password" type="password" autoComplete="off" data-1p-ignore value={password} onChange={e => setPassword(e.target.value)} required />}
            {error && !question && <Note tone="bad">{error}</Note>}
            <div className="row"><Button type="submit" look="main" disabled={busy || how === 'made' && !made}>{busy ? 'Connecting…' : old ? 'Save' : 'Connect'}</Button><a className="btn" href="#/connect">Cancel</a></div>
          </form>
        </Card>
        {ssh ? (
          <Card title="Which way to sign in">
            <p><b>A new key made here</b> is the safest. The controller keeps the private half encrypted, and you add the public half to the server:</p>
            <ul className="notes">
              <li>Unraid: Users, then root, then SSH authorized keys. SSH also has to be on, under Settings, Management Access.</li>
              <li>Proxmox and other Linux servers: add the line to <code>~/.ssh/authorized_keys</code> of that user.</li>
            </ul>
            <p>To take the access away again, delete that line on the server.</p>
            <p className="m">The login is tried once before it is saved. It is encrypted with your vault passphrase, and never shown again.</p>
          </Card>
        ) : (
          <Card title="Which user to choose">
            <p>Make a user for the controller with read-only access to the shares you want to browse. On Unraid that is under Users, and then under Shares for each share.</p>
            <p>Guest access doesn't work here, because it has no protection against someone changing files on the way.</p>
            <p className="m">The login is tried once before it is saved. It is encrypted with your vault passphrase, and never shown again.</p>
          </Card>
        )}
      </div>
      {question && (
        <Dialog title={changed ? "This server's host key changed" : 'Is this your server?'} onClose={() => { setQuestion(undefined); clear() }}>
          {changed
            ? <Note tone="warn">Reinstalling the server changes its key. If you didn't, someone may be pretending to be it: find out before you accept.</Note>
            : <p>From now on, the controller will only sign in to a server with exactly this key.</p>}
          <dl>
            {changed && <><dt>Before</dt><dd><code>{old!.fingerprint}</code></dd></>}
            <dt>{changed ? 'Now' : 'Host key fingerprint'}</dt><dd><code>{question.fingerprint}</code></dd>
            <dt>To compare it, run this on the server</dt><dd><code>ssh-keygen -lf {keyFile(question.key)}</code></dd>
          </dl>
          {how === 'keep' && <Note>With a new host key, you also have to enter the credential again.</Note>}
          {error && <Note tone="bad">{error}</Note>}
          <div className="row">
            <Button look={changed ? 'danger' : 'main'} disabled={busy || how === 'keep'} onClick={() => run(() => save(question.key))}>{busy ? 'Connecting…' : 'Accept and connect'}</Button>
            <Button onClick={() => { setQuestion(undefined); clear() }}>Cancel</Button>
          </div>
        </Dialog>
      )}
    </>
  )
}
