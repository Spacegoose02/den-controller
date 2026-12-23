export type Connection = {
  id: string; kind: 'ssh' | 'smb'; name: string; host: string; port: number; user: string
  auth: 'key' | 'password'; fingerprint?: string
}
export const usualPort = { ssh: 22, smb: 445 }
export const place = (c: Connection) =>
  `${c.user} at ${c.host.includes(':') ? `[${c.host}]` : c.host}${c.port === usualPort[c.kind] ? '' : ' port ' + c.port}`
