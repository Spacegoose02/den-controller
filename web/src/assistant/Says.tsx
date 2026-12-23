import { Fragment, type ReactNode } from 'react'

/** Bold and code. Links stay plain text, so an answer can't lead anywhere by a click. */
const inline = (s: string): ReactNode[] =>
  s.split(/(`[^`]+`|\*\*[^*]+\*\*)/).map((x, i) =>
    x.length > 2 && x.startsWith('`') && x.endsWith('`') ? <code key={i}>{x.slice(1, -1)}</code>
      : x.length > 4 && x.startsWith('**') && x.endsWith('**') ? <b key={i}>{inline(x.slice(2, -2))}</b>
        : <Fragment key={i}>{x}</Fragment>)

const bullet = /^\s*[-*•]\s+/
const number = /^\s*\d+[.)]\s+/

/** Shows an AI's answer: paragraphs, lists, bold and code, built as elements and never as HTML. */
export function Says({ text }: { text: string }) {
  const out: ReactNode[] = []
  const lines = text.split('\n')
  for (let i = 0; i < lines.length;) {
    const l = lines[i]
    if (!l.trim()) { i++; continue }
    if (l.trimStart().startsWith('```')) {
      const code: string[] = []
      for (i++; i < lines.length && !lines[i].trimStart().startsWith('```'); i++) code.push(lines[i])
      i++
      out.push(<pre key={i}><code>{code.join('\n')}</code></pre>)
      continue
    }
    const kind = bullet.test(l) ? bullet : number.test(l) ? number : undefined
    if (kind) {
      const start = parseInt(l) || 1
      const items: string[] = []
      for (; i < lines.length; i++) {
        if (kind.test(lines[i])) items.push(lines[i].replace(kind, ''))
        else if (/^\s+\S/.test(lines[i])) items[items.length - 1] += '\n' + lines[i].trim().replace(bullet, '– ')
        else if (lines[i].trim() || !kind.test(lines[i + 1] ?? '')) break
      }
      const li = items.map((x, n) => <li key={n}>{x.split('\n').map((y, m) => <div key={m}>{inline(y)}</div>)}</li>)
      out.push(kind === bullet ? <ul key={i}>{li}</ul> : <ol key={i} start={start}>{li}</ol>)
      continue
    }
    const head = /^#{1,6}\s+(.*)/.exec(l)
    if (head) { out.push(<p key={i}><b>{inline(head[1].replaceAll('**', ''))}</b></p>); i++; continue }
    const para: string[] = []
    for (; i < lines.length && lines[i].trim() && !bullet.test(lines[i]) && !number.test(lines[i]) && !/^(#{1,6}\s|\s*```)/.test(lines[i]); i++) para.push(lines[i])
    out.push(<p key={i}>{para.map((x, n) => <Fragment key={n}>{n > 0 && <br />}{inline(x)}</Fragment>)}</p>)
  }
  return <div className="ai-says">{out}</div>
}
