import { useState } from 'react'
import './Script.css'
import { Button, Note, useAction } from './ui'

/** Commands for the owner to paste into a terminal. */
export function Script({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  const { error, run } = useAction()
  const copy = () => run(async () => {
    try { await navigator.clipboard.writeText(text) } catch { throw new Error("The browser didn't allow copying.") }
    setCopied(true)
    setTimeout(() => setCopied(false), 2000)
  })
  return (
    <>
      <pre className="script" tabIndex={0} aria-label="Commands to paste">{text}</pre>
      {error && <Note tone="bad">{error}</Note>}
      {/* The clipboard needs https. */}
      {isSecureContext && <div className="row"><Button onClick={copy}>{copied ? 'Copied' : 'Copy the commands'}</Button></div>}
    </>
  )
}
