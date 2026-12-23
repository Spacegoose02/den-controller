import { useEffect, useRef, useState } from 'react'
import { FitAddon } from '@xterm/addon-fit'
import { Terminal as Xterm } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { api } from '../api'
import { Button, Note, Tag } from '../ui'
import { place, type Connection } from './types'

/** The theme's colors for the terminal. Where two are too alike, xterm raises the contrast. */
function look() {
  const css = getComputedStyle(document.documentElement)
  const v = (n: string) => css.getPropertyValue('--' + n).trim()
  return {
    minimumContrastRatio: 4.5,
    fontFamily: v('font-mono') || 'monospace',
    theme: {
      background: v('surface'), foreground: v('text'), cursor: v('accent'), cursorAccent: v('surface'),
      selectionBackground: v('accent'), selectionForeground: v('on-accent'),
      black: v('surface-2'), red: v('danger'), green: v('ok'), yellow: v('warn'),
      blue: v('info'), magenta: v('accent-2'), cyan: v('chart-1'), white: v('text'),
      brightBlack: v('text-muted'), brightRed: v('danger'), brightGreen: v('ok'), brightYellow: v('warn'),
      brightBlue: v('info'), brightMagenta: v('accent-2'), brightCyan: v('chart-1'), brightWhite: v('text'),
    },
  }
}

/** The content policy blocks the style elements xterm makes, so their rules go in style sheets that it allows. */
function allowStyles(root: HTMLElement) {
  const sheets = new Map<HTMLStyleElement, CSSStyleSheet>()
  const sync = () => {
    const found = new Set(root.querySelectorAll('style'))
    for (const s of found) {
      let sheet = sheets.get(s)
      if (!sheet) {
        sheets.set(s, sheet = new CSSStyleSheet())
        document.adoptedStyleSheets.push(sheet)
      }
      sheet.replaceSync(s.textContent ?? '')
    }
    for (const [s, sheet] of sheets) if (!found.has(s)) drop(s, sheet)
  }
  const drop = (s: HTMLStyleElement, sheet: CSSStyleSheet) => {
    sheets.delete(s)
    document.adoptedStyleSheets = document.adoptedStyleSheets.filter(x => x !== sheet)
  }
  const watch = new MutationObserver(l => {
    if (l.some(m => m.target.nodeName === 'STYLE' || m.target.parentNode?.nodeName === 'STYLE' || [...m.addedNodes, ...m.removedNodes].some(n => n.nodeName === 'STYLE'))) sync()
  })
  watch.observe(root, { childList: true, subtree: true, characterData: true })
  sync()
  return () => { watch.disconnect(); for (const [s, sheet] of sheets) drop(s, sheet) }
}

const keys: [string, string][] = [['Esc', '\x1b'], ['Tab', '\t'], ['←', 'D'], ['↑', 'A'], ['↓', 'B'], ['→', 'C'], ['|', '|'], ['~', '~'], ['/', '/'], ['-', '-']]
const names: Record<string, string> = { '←': 'Left', '↑': 'Up', '↓': 'Down', '→': 'Right' }

export default function Terminal({ c }: { c: Connection }) {
  const box = useRef<HTMLDivElement>(null)
  const type = useRef<(s: string, arrow?: boolean) => void>(() => {})
  const ctrl = useRef(false)
  const [ctrlOn, setCtrlOn] = useState(false)
  const [state, setState] = useState<'opening' | 'open' | 'ended'>('opening')
  const [why, setWhy] = useState('')
  const [turn, setTurn] = useState(0)
  const hold = (on: boolean) => { ctrl.current = on; setCtrlOn(on) }

  useEffect(() => {
    const el = box.current!
    const l = look()
    const term = new Xterm({ ...l, fontSize: 15, cursorBlink: true, scrollback: 5000 })
    const fit = new FitAddon()
    term.loadAddon(fit)
    let ws: WebSocket | undefined
    let left = false
    let forget = () => {}
    const ended = (reason: string) => { if (!left) { setWhy(reason); setState('ended') } }
    const send = (s: string) => {
      const b = new TextEncoder().encode(s)
      // Big pastes go in pieces, because the controller limits a message's size.
      if (ws?.readyState === WebSocket.OPEN) for (let i = 0; i < b.length; i += 65536) ws.send(b.slice(i, i + 65536))
    }
    type.current = (s, arrow) => { send(arrow ? (term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[') + s : s); term.focus() }
    term.onData(s => {
      if (ctrl.current && /^[a-z@[\\\]^_ ]$/i.test(s)) s = String.fromCharCode(s.toUpperCase().charCodeAt(0) & 31)
      if (ctrl.current) hold(false)
      send(s)
    })
    // With text selected, Ctrl+C copies it instead of interrupting.
    term.attachCustomKeyEventHandler(e => {
      if (e.type === 'keydown' && e.ctrlKey && !e.altKey && !e.metaKey && e.key.toLowerCase() === 'c' && term.hasSelection()) {
        setTimeout(() => term.clearSelection())
        return false
      }
      return true
    })
    term.onResize(({ cols, rows }) => { if (ws?.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ cols, rows })) })
    const resized = new ResizeObserver(() => fit.fit())

    void (async () => {
      setState('opening')
      setWhy('')
      // Letters are measured once, so their font has to be there first.
      await document.fonts.load('15px ' + l.fontFamily).catch(() => {})
      if (left) return
      forget = allowStyles(el)
      term.open(el)
      fit.fit()
      resized.observe(el)
      try {
        const { id } = await api<{ id: string }>('POST', `/connections/${c.id}/terminal`, { cols: term.cols, rows: term.rows })
        if (left) return // nobody attaches to it, so the controller ends it
        ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/terminals/${id}`)
      } catch (e) {
        ended((e as Error).message)
        return
      }
      ws.binaryType = 'arraybuffer'
      ws.onopen = () => {
        setState('open')
        ws!.send(JSON.stringify({ cols: term.cols, rows: term.rows }))
        term.focus()
      }
      ws.onmessage = m => term.write(new Uint8Array(m.data as ArrayBuffer))
      ws.onclose = e => {
        ended(e.reason ? e.reason[0].toUpperCase() + e.reason.slice(1) + '.' : 'The connection to the controller was lost.')
        // Shows the sign-in page if that is why.
        api('GET', '/account', undefined, true).catch(() => {})
      }
    })()
    return () => {
      left = true
      resized.disconnect()
      ws?.close()
      term.dispose()
      forget()
    }
  }, [c.id, turn])

  return (
    <>
      <div className="head">
        <div><h1>{c.name}</h1><p>{place(c)}</p></div>
        <div className="row">
          <Tag tone={state === 'open' ? 'ok' : state === 'opening' ? 'info' : 'idle'} icon={state === 'opening' ? 'sync' : undefined}>{state === 'open' ? 'Connected' : state === 'opening' ? 'Connecting…' : 'Ended'}</Tag>
          <a className="btn" href="#/connect">{state === 'ended' ? 'All connections' : 'Close terminal'}</a>
        </div>
      </div>
      {state === 'ended' && <><Note>{why}</Note><div className="row"><Button look="main" onClick={() => setTurn(turn + 1)}>Open again</Button></div></>}
      <div className="card conn-term"><div ref={box} /></div>
      <div className="row conn-keys" role="group" aria-label="Extra keys">
        <Button aria-pressed={ctrlOn} className={ctrlOn ? 'main' : ''} onClick={() => { hold(!ctrl.current); type.current('') }}>Ctrl</Button>
        {keys.map(([k, s]) => <Button key={k} aria-label={names[k]} disabled={state !== 'open'} onClick={() => type.current(s, k in names)}>{k}</Button>)}
      </div>
      <p className="onbg conn-help">Leaving this page ends the shell. So do signing out, locking the vault, and 30 minutes without typing or using the controller. The activity log shows when a terminal was open, not what was typed.</p>
    </>
  )
}
