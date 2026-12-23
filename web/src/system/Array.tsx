import type { Section } from '../extend'
import { Card, Tag } from '../ui'

export const section: Section = {
  order: 60,
  shows: s => !!s.status.data?.array,
  Component: ({ s }) => {
    const a = s.status.data!.array!
    return (
      <Card title="Array" side={a.state === 'started' ? <Tag tone="ok">Started</Tag> : a.state === 'stopped' ? <Tag tone="idle" icon="stopped">Stopped</Tag> : <Tag tone="bad">Problem</Tag>}>
        <p>{a.state === 'stopped' ? 'Start it again, together with what was stopped before it.' : 'Stop it safely: virtual machines and containers first, then the array.'}</p>
        {a.busy && <p>Now running: {a.busy}.</p>}
        <a className="btn" href="#/shutdown">Open Shutdown</a>
      </Card>
    )
  },
}
