import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { api, ApiError, type AISettings, type Chat, type Suggestion } from '../api'
import { ConfirmAction, words } from '../Controls'
import type { Page } from '../extend'
import '../assistant/assistant.css'
import { Says } from '../assistant/Says'
import { ago, Button, Card, Dialog, Field, Icon, Note, Tag, useAction } from '../ui'

export const page: Page = { id: 'assistant', name: 'Assistant', icon: 'chat', order: 15, Component: Assistant }

function Assistant({ path }: { path: string[] }) {
  const [ai, setAI] = useState<AISettings>()
  const { error, run } = useAction()
  const load = useCallback(async () => setAI(await api<AISettings>('GET', '/assistant')), [])
  useEffect(() => { void run(load) }, [load]) // eslint-disable-line
  if (!ai) return error ? <Note tone="bad">{error}</Note> : <p className="onbg">Loading…</p>
  const setup = path[1] === 'setup'
  return (
    <>
      <div className="head">
        <div><h1>{setup ? 'Assistant setup' : 'Assistant'}</h1><p>{setup ? 'Choose who can look at your systems and suggest what to do' : 'It looks at your systems and suggests. You decide.'}</p></div>
        {setup ? <a className="btn" href="#/assistant"><Icon name="back" />Back to the chat</a> : <a className="btn" href="#/assistant/setup"><Icon name="gear" />Set up</a>}
      </div>
      {setup ? <><Model ai={ai} reload={load} /><Apps ai={ai} reload={load} /></> : <Talk on={!!ai.model.provider} model={ai.model.model} />}
    </>
  )
}

const starters = ['What should I look at first?', 'Which updates matter most?', 'Is any storage filling up?', 'Is anything stopped that should be running?']

function Talk({ on, model }: { on: boolean; model: string }) {
  const [chat, setChat] = useState<Chat>()
  const [text, setText] = useState('')
  const [problem, setProblem] = useState('')
  const { busy, error, run, form } = useAction()
  const end = useRef<HTMLDivElement>(null)
  const id = useId()
  const load = useCallback(async (background = true) => {
    try {
      setChat(await api<Chat>('GET', '/assistant/chat', undefined, background))
      setProblem('')
    } catch (e) {
      setProblem((e as Error).message)
    }
  }, [])
  const writing = !!chat?.busy
  useEffect(() => { void load(false) }, [load])
  useEffect(() => {
    // One request at a time, so that a slow connection doesn't pile them up.
    let t = 0, gone = false
    const next = () => { t = window.setTimeout(async () => { if (!document.hidden) await load(); if (!gone) next() }, writing ? 400 : 10_000) }
    next()
    return () => { gone = true; clearTimeout(t) }
  }, [writing, load])
  const last = chat?.items.at(-1)
  const size = (chat?.items.length ?? 0) * 1e6 + (last?.text.length ?? 0)
  useEffect(() => { if (writing) end.current?.scrollIntoView({ block: 'nearest' }) }, [size, writing])
  if (!chat) return problem ? <Note tone="bad">{problem}</Note> : <p className="onbg">Loading…</p>

  const say = async (text: string) => { await api('POST', '/assistant/chat', { text }); setText(''); await load() }
  const here = new Set(chat.items.filter(i => i.role === 'suggestion').map(i => i.text))
  // What outside apps suggest has no place in the chat, so it gets its own card.
  const others = chat.suggestions.filter(s => s.state === 'waiting' && !here.has(s.id))
  return (
    <>
      {others.length > 0 && <Card title="Waiting for you" side={`${others.length} suggested`}>{others.map(s => <Suggested key={s.id} s={s} reload={load} />)}</Card>}
      {problem && <Note tone="bad">{problem}</Note>}
      {!on && (
        <Card title="Choose a model first">
          <p>The chat can use a model on your own network, such as Ollama, or Claude with your own API key. Nothing is sent anywhere until you choose.</p>
          <a className="btn main" href="#/assistant/setup">Set up the assistant</a>
        </Card>
      )}
      {on && (
        <Card title="Chat" side={model}>
          {chat.items.length === 0 && <><p>Ask about your servers, updates, storage or what happened. It can suggest to start, stop or restart something, and nothing runs until you approve it.</p>
            <div className="row">{starters.map(s => <Button key={s} disabled={busy} onClick={() => run(() => say(s))}>{s}</Button>)}</div></>}
          {chat.items.length > 0 && (
            <div className="ai-chat" role="log" aria-label="Conversation">
              {chat.items.map((m, i) => {
                const s = m.role === 'suggestion' && chat.suggestions.find(x => x.id === m.text)
                return m.role === 'user' ? <div key={i} className="ai-mine">{m.text}</div>
                  : m.role === 'assistant' ? <Says key={i} text={m.text} />
                    : m.role === 'tool' ? <div key={i} className="m st"><Icon name="info" />{m.text}</div>
                      : m.role === 'error' ? <Note key={i} tone="warn">{m.text}</Note>
                        : s ? <Suggested key={i} s={s} reload={load} /> : null
              })}
              {writing && <Tag tone="info" icon="sync">{last?.role === 'assistant' ? 'Writing…' : 'Thinking…'}</Tag>}
            </div>
          )}
          <form onSubmit={form(() => say(text))}>
            <div className="field">
              <label htmlFor={id}>Message</label>
              <textarea id={id} rows={2} maxLength={8000} value={text} onChange={e => setText(e.target.value)} required
                onKeyDown={e => { if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); e.currentTarget.form?.requestSubmit() } }} />
            </div>
            {error && <Note tone="bad">{error}</Note>}
            <div className="row">
              {writing ? <Button icon="stopped" onClick={() => run(async () => { await api('POST', '/assistant/chat/stop'); await load() })}>Stop</Button>
                : <Button type="submit" look="main" disabled={busy || !text.trim()}>Send</Button>}
              {chat.items.length > 0 && <Button disabled={busy} onClick={() => run(async () => { await api('DELETE', '/assistant/chat'); await load() })}>New chat</Button>}
            </div>
          </form>
          <div ref={end} />
          <p className="m">AI makes mistakes, so check what matters. The chat is deleted when you sign out.</p>
        </Card>
      )}
    </>
  )
}

function Suggested({ s, reload }: { s: Suggestion; reload: () => Promise<void> }) {
  const [ask, setAsk] = useState(false)
  const { busy, error, run, clear } = useAction()
  const item = { name: s.item, kind: s.kind }
  const { button, icon } = words(s.action, item)
  const answer = async (a: 'approve' | 'dismiss') => { if (await run(async () => { await api('POST', `/assistant/suggestions/${s.id}/${a}`); await reload() })) setAsk(false) }
  return (
    <div className="ai-suggest">
      <div className="lr wrap"><b>{button} {s.item} on {s.system}</b><span className="m">Suggested by {s.by}, {ago(s.at)}</span></div>
      {s.reason && <p><span className="m">Its reason: </span>{s.reason}</p>}
      {error && !ask && <Note tone="bad">{error}</Note>}
      {s.state === 'waiting' && <div className="row">
        <Button look="main" icon={icon} disabled={busy} onClick={() => { clear(); if (s.action === 'start') void answer('approve'); else setAsk(true) }}>{button}</Button>
        <Button disabled={busy} onClick={() => answer('dismiss')}>Dismiss</Button>
      </div>}
      {s.state === 'approved' && <div className="lr wrap"><Tag tone="ok">You approved this</Tag><a href={'#//system/' + s.systemId}>See {s.system}</a></div>}
      {s.state === 'dismissed' && <Tag tone="idle" icon="bad">Dismissed</Tag>}
      {s.state === 'expired' && <Tag tone="idle">Too old to approve</Tag>}
      {ask && <ConfirmAction action={s.action} item={item} busy={busy} error={error} go={() => answer('approve')} cancel={() => setAsk(false)} />}
    </div>
  )
}

type Provider = 'claude' | 'compatible'

function Model({ ai, reload }: { ai: AISettings; reload: () => Promise<void> }) {
  const old = ai.model
  const [provider, setProvider] = useState<Provider>(old.provider || 'compatible')
  const [url, setUrl] = useState(old.provider === 'compatible' ? old.url : '')
  const [key, setKey] = useState('')
  const [model, setModel] = useState(old.model)
  const [list, setList] = useState<string[]>()
  const [typed, setTyped] = useState(false)
  const [allowHttp, setAllowHttp] = useState(old.url.startsWith('http://'))
  const [saved, setSaved] = useState(false)
  const { busy, error, run, form, clear } = useAction()
  const id = useId()
  const plain = provider === 'compatible' && url.trim().toLowerCase().startsWith('http://')
  const keeps = old.hasKey && old.provider === provider && (provider === 'claude' || url === old.url)
  const input = { provider, url, key, model, allowHttp: plain && allowHttp }
  const restart = () => { setList(undefined); setTyped(false); setSaved(false); clear() }
  const find = async () => {
    let l: string[]
    try {
      l = await api<string[]>('POST', '/assistant/models', input)
    } catch (e) {
      // Some services don't list their models, so the name has to be typed.
      if (e instanceof ApiError && e.message.includes("doesn't list its models")) { setTyped(true); return }
      throw e
    }
    if (l.length === 0) throw new Error('This service has no models yet. Install one there first.')
    setList(l)
    if (!l.includes(model)) setModel(provider === 'claude' && l.includes('claude-opus-5-6') ? 'claude-opus-5-6' : l[0])
  }
  const save = async () => { await api('PUT', '/assistant/model', input); setKey(''); restart(); setSaved(true); await reload() }
  const ready = !!list || typed
  return (
    <Card title="Model for the chat" side={old.provider ? <Tag tone="ok">{old.model}</Tag> : 'Off'}>
      <form onSubmit={form(ready ? save : find)}>
        <fieldset><legend>Use</legend><div className="row">
          {([['compatible', 'My own model server'], ['claude', 'Claude']] as const).map(([p, name]) => (
            <label key={p} className="pick"><input type="radio" name="provider" checked={provider === p} onChange={() => { setProvider(p); setKey(''); setModel(old.provider === p ? old.model : ''); restart() }} />{name}</label>
          ))}
        </div></fieldset>
        {provider === 'compatible'
          ? <Note>Works with Ollama, LM Studio, llama.cpp and any service with an OpenAI-compatible API. The chat, with the names and state of your systems and the logs it reads, goes to this address. The model has to support tools, and needs a context size of at least 16,000 tokens.</Note>
          : <Note tone="warn">The chat, with the names and state of your systems and the logs it reads, leaves your network and goes to Anthropic. It is billed to your own Anthropic account. Your systems' addresses and stored credentials are left out, and logs have what looks secret hidden, but they can name devices and people.</Note>}
        {provider === 'compatible' && <Field label="Address" value={url} onChange={e => { setUrl(e.target.value); restart() }} placeholder="http://192.168.1.10:11434" autoCapitalize="none" spellCheck={false} required />}
        {plain && <label className="check"><input type="checkbox" checked={allowHttp} onChange={e => setAllowHttp(e.target.checked)} required />Allow this without encryption. Others on your network could read the chat.</label>}
        <Field label="API key" type="password" autoComplete="off" data-1p-ignore help={keeps ? 'Leave empty to keep the stored one' : provider === 'compatible' ? 'Leave empty if the server has none' : 'Make one in the Claude Console, under API keys. Setting a spend limit there is a good idea.'}
          value={key} onChange={e => { setKey(e.target.value); restart() }} required={provider === 'claude' && !keeps} />
        {list && (
          <div className="field"><label htmlFor={id}>Model</label>
            <select id={id} value={model} onChange={e => setModel(e.target.value)}>{list.map(m => <option key={m}>{m}</option>)}</select></div>
        )}
        {typed && <Field label="Model" help="This service doesn't list its models, so type the name" value={model} onChange={e => setModel(e.target.value)} autoCapitalize="none" spellCheck={false} required />}
        {error && <Note tone="bad">{error}</Note>}
        {saved && <Note tone="ok">Saved. The chat is ready.</Note>}
        <div className="row">
          <Button type="submit" look="main" disabled={busy}>{busy ? 'Connecting…' : ready ? 'Save' : 'Find models'}</Button>
          {old.provider && <Button disabled={busy} onClick={() => run(async () => { await api('DELETE', '/assistant/model'); setModel(''); restart(); await reload() })}>Turn off the chat</Button>}
        </div>
      </form>
    </Card>
  )
}

function Apps({ ai, reload }: { ai: AISettings; reload: () => Promise<void> }) {
  const [name, setName] = useState('')
  const [suggest, setSuggest] = useState(true)
  const [made, setMade] = useState<{ name: string; token: string }>()
  const { busy, error, run, form } = useAction()
  const address = location.origin + '/mcp'
  const add = async () => {
    const r = await api<{ token: string }>('POST', '/assistant/apps', { name, suggest })
    setMade({ name, token: r.token })
    setName('')
    await reload()
  }
  return (
    <Card title="Outside AI apps" side={ai.apps.length ? `${ai.apps.length} connected` : 'None'}>
      <p>Apps that speak MCP, such as Claude Code, can look at your systems too. Each gets its own token. They can never run anything: what they suggest waits on the Assistant page for you.</p>
      {ai.apps.length > 0 && <ul className="list">{ai.apps.map(t => (
        <li key={t.id}><div><b>{t.name}</b><div className="m">{t.suggest ? 'Can look and suggest' : 'Can only look'}. {t.usedAt ? 'Last used ' + ago(t.usedAt) : 'Not used yet'}</div></div>
          <Button look="danger" disabled={busy} onClick={() => run(async () => { await api('DELETE', '/assistant/apps/' + t.id); await reload() })}>Disconnect</Button></li>
      ))}</ul>}
      <form onSubmit={form(add)}>
        <Field label="Name of the app" value={name} onChange={e => setName(e.target.value)} placeholder="Claude Code on my laptop" maxLength={40} required />
        <label className="check"><input type="checkbox" checked={suggest} onChange={e => setSuggest(e.target.checked)} />It may suggest actions</label>
        {error && <Note tone="bad">{error}</Note>}
        <Button type="submit" disabled={busy}>Make a token</Button>
      </form>
      <p className="m">If the app uses a cloud AI, the names and state of your systems and the logs it reads go there.</p>
      {made && (
        <Dialog title={`Connect ${made.name}`} onClose={() => setMade(undefined)}>
          <p>This token is shown only once. Whoever has it can see your systems through this controller.</p>
          <dl><dt>Address</dt><dd><code className="ai-copy">{address}</code></dd><dt>Token</dt><dd><code className="ai-copy">{made.token}</code></dd>
            <dt>For Claude Code, run this instead</dt><dd><code className="ai-copy">{`claude mcp add --transport http den-controller ${address} --header "Authorization: Bearer ${made.token}"`}</code></dd></dl>
          <div className="row"><Button look="main" onClick={() => setMade(undefined)}>Done</Button></div>
        </Dialog>
      )}
    </Card>
  )
}
