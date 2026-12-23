import { Charts } from '../Chart'
import type { System } from '../api'
import type { Section } from '../extend'
import { Card } from '../ui'

export const section: Section = {
  order: 110,
  shows: () => true,
  Component: ({ s }: { s: System }) => (
    <Card title="History">
      <Charts key={s.id} system={s.id} />
      {!!s.status.data?.notes?.length && <ul className="notes m">{s.status.data.notes.map(n => <li key={n}>{n}</li>)}</ul>}
    </Card>
  ),
}
