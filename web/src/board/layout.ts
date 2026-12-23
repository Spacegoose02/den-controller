import type { System } from '../api'
import { cards as extra, type BoardCard } from '../extend'

/** How large a card is, in columns of 12 and rows. The server checks the same limits. */
export type Place = { id: string; w: number; h: number }
export type Layout = { cards: Place[]; hidden: string[] }
export type Item = { id: string; name: string; system?: System; card?: BoardCard }
export const minW = 3, maxW = 12, minH = 2, maxH = 8

export const sizes = [
  { name: 'Small', w: 3, h: 2 }, { name: 'Medium', w: 4, h: 3 }, { name: 'Half', w: 6, h: 3 }, { name: 'Large', w: 6, h: 4 }, { name: 'Full', w: 12, h: 4 },
]

export function items(list: System[]): Item[] {
  return [
    ...extra.filter(c => c.shows?.(list) ?? true).map(card => ({ id: card.id, name: card.name, card })),
    ...list.map(system => ({ id: 'sys:' + system.id, name: system.name, system })),
  ]
}

/** What fits a system best before the owner decides: many nodes need room, and one without a load needs little. */
function natural(s: System): [number, number] {
  const n = s.status.data?.nodes ?? []
  if (n.length > 1) return [7, 4]
  return n.some(x => x.cpu >= 0 || x.memory >= 0) ? [4, 3] : [3, 2]
}
const start = (i: Item): Place => {
  const [w, h] = i.system ? natural(i.system) : [i.card!.w, i.card!.h]
  return { id: i.id, w, h }
}

/** Groups cards of one height into full rows, so that the page has no holes. */
function rows(l: Place[]): Place[] {
  const out: Place[] = []
  for (const h of [...new Set(l.map(p => p.h))].sort((a, b) => b - a)) {
    const same = l.filter(p => p.h === h)
    const total = same.reduce((n, p) => n + p.w, 0)
    const count = Math.ceil(total / 12)
    for (let r = 0, at = 0; r < count; r++) {
      const row = same.slice(at, at += Math.ceil((same.length - at) / (count - r))).map(p => ({ ...p }))
      let left = 12 - row.reduce((n, p) => n + p.w, 0)
      // Too wide together, as when two systems with many nodes meet.
      for (; left < 0; left++) row.reduce((a, b) => (b.w > a.w ? b : a)).w--
      for (; left > 0; left--) row.reduce((a, b) => (b.w < a.w ? b : a)).w++
      out.push(...row)
    }
  }
  return out
}

/** The layout to show: the saved one with whatever is new since, or else one made for these systems. */
export function arrange(all: Item[], saved: Layout | null): Layout {
  const on = (i: Item) => i.system || i.card!.start
  if (!saved) return { cards: rows(all.filter(on).map(start)), hidden: all.filter(i => !on(i)).map(i => i.id) }
  // A removed system goes. A card with nothing to show right now, such as a UPS, keeps its place.
  const ids = new Set(all.map(i => i.id))
  const stays = (id: string) => ids.has(id) || !id.startsWith('sys:')
  const known = new Set([...saved.cards.map(p => p.id), ...saved.hidden])
  const fresh = all.filter(i => !known.has(i.id))
  return {
    cards: [...saved.cards.filter(p => stays(p.id)), ...fresh.filter(on).map(start)],
    hidden: [...saved.hidden.filter(stays), ...fresh.filter(i => !on(i)).map(i => i.id)],
  }
}

export function move(l: Layout, id: string, to: number): Layout {
  const from = l.cards.findIndex(p => p.id === id)
  if (from < 0 || to < 0 || to >= l.cards.length || to === from) return l
  const cards = [...l.cards]
  cards.splice(to, 0, ...cards.splice(from, 1))
  return { ...l, cards }
}
const limit = (n: number, low: number, high: number) => Math.min(high, Math.max(low, Math.round(n)))
export const resize = (l: Layout, id: string, w: number, h: number): Layout =>
  ({ ...l, cards: l.cards.map(p => (p.id === id ? { id, w: limit(w, minW, maxW), h: limit(h, minH, maxH) } : p)) })
export const hide = (l: Layout, id: string): Layout => ({ cards: l.cards.filter(p => p.id !== id), hidden: [...l.hidden, id] })
export const show = (l: Layout, i: Item): Layout => ({ cards: [...l.cards, start(i)], hidden: l.hidden.filter(x => x !== i.id) })
