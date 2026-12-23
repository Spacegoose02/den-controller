import type { Guest, System } from './api'
import { Icon } from './ui'

/** The address of the Logs page for a system, one of its guests, and one of their logs. */
export const logPath = (system: string, guest = '', source = '') =>
  '#/logs/' + [system, guest, source].map(encodeURIComponent).join('/').replace(/\/+$/, '')

export function LogLink({ s, g }: { s: System; g?: Guest }) {
  if (!s.logs || (g && !s.logs.includes(g.kind))) return null
  return <a className="btn" href={logPath(s.id, g?.id)} aria-label={`Logs of ${g?.name ?? s.name}`} title="Logs"><Icon name="log" /><span>Logs</span></a>
}
