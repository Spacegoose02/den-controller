import type { Supply } from '../api'
import type { Section } from '../extend'
import { Card, Meter, Tag } from '../ui'

/** What a printer says about its ink and toner. */
export const section: Section = {
  order: 10,
  shows: s => !!s.status.data?.supplies?.length,
  Component: ({ s }) => <Supplies list={s.status.data!.supplies!} />,
}

const Supplies = ({ list }: { list: Supply[] }) => (
  <Card title="Ink and toner" className="flush">
    <table>
      <thead><tr><th>Name</th><th>State</th><th>Level</th></tr></thead>
      <tbody>{list.map((x, i) => (
        <tr key={i + x.name}>
          <td><b>{x.name}</b></td>
          <td>{x.state === 'idle' ? <Tag tone="idle">Unknown</Tag> : x.state === 'ok' ? <Tag tone="ok">OK</Tag>
            : <Tag tone={x.state === 'bad' ? 'bad' : 'warn'}>{x.waste ? 'Nearly full' : x.state === 'bad' ? 'Empty' : 'Low'}</Tag>}</td>
          <td>{x.level < 0 ? <span className="m">{x.detail}</span> : <Meter label={x.waste ? 'Full' : 'Left'} value={x.level} level={x.state === 'bad' ? 'full' : x.state === 'warn' ? 'high' : ''} />}</td>
        </tr>
      ))}</tbody>
    </table>
  </Card>
)
