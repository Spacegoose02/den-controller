import { useRef, useState, type CSSProperties, type KeyboardEvent, type PointerEvent } from 'react'
import { api, type System } from '../api'
import { useLoad } from '../health'
import { Button, Note, useAction } from '../ui'
import { arrange, hide, items, move, resize, show, sizes, type Item, type Layout, type Place } from './layout'
import { SystemBody } from './SystemBody'
import './board.css'

/** The Systems page: cards that the owner can move, resize, hide and add. */
export function Board({ list, reload }: { list: System[]; reload: () => Promise<void> }) {
  const saved = useLoad<{ layout: Layout | null }>('/board', 300)
  const [own, setOwn] = useState<Layout | null>() // saved in this visit, so newer than what was loaded
  const [draft, setDraft] = useState<Layout>()
  const [said, setSaid] = useState('')
  const { busy, error, run } = useAction()

  const all = items(list)
  const byId = new Map(all.map(i => [i.id, i]))
  // Without an answer yet, wait, so that the cards don't jump. With an error, show them all the same.
  const ready = own !== undefined || saved.data || saved.error
  const layout = draft ?? arrange(all, own !== undefined ? own : saved.data?.layout ?? null)
  const change = (f: (l: Layout) => Layout) => setDraft(l => l && f(l))

  const trouble = list.filter(s => !['ok', 'checking'].includes(s.status.state)).length
  const save = () => run(async () => {
    await api('PUT', '/board', draft)
    setOwn(draft!)
    setDraft(undefined)
  })
  const reset = () => run(async () => {
    await api('DELETE', '/board')
    setOwn(null)
    setDraft(undefined)
  })
  const step = (i: Item, by: number) => {
    const to = layout.cards.findIndex(p => p.id === i.id) + by
    if (to < 0 || to >= layout.cards.length) return
    change(l => move(l, i.id, to))
    setSaid(`${i.name} is now card ${to + 1} of ${layout.cards.length}`)
  }

  return (
    <>
      <div className="head">
        <div>
          <h1>Systems</h1>
          <p>{trouble ? `${trouble} of ${list.length} need attention` : `All ${list.length} are healthy`}</p>
        </div>
        <div className="row">
          {draft
            ? <><Button look="main" icon="ok" disabled={busy} onClick={save}>Done</Button><Button disabled={busy} onClick={() => setDraft(undefined)}>Cancel</Button></>
            : <><Button icon="grid" disabled={!ready} onClick={() => setDraft(layout)}>Arrange</Button><a className="btn" href="#//add">Add a system</a></>}
        </div>
      </div>
      {error && <Note tone="bad">{error}</Note>}
      {draft && (
        <div className="board-tray">
          <p>Drag a card to move it. On a touch screen, drag it by its arrows. Pick a size, or pull the corner.</p>
          {draft.hidden.length > 0 && <div className="row"><span className="m">Hidden:</span>{draft.hidden.map(id => byId.get(id)).filter(i => !!i).map(i =>
            <Button key={i.id} icon="plus" aria-label={`Show ${i.name}`} onClick={() => { change(l => show(l, i)); setSaid(`${i.name} is shown again, at the end`) }}>{i.name}</Button>)}</div>}
          <Button disabled={busy} onClick={reset}>Go back to the automatic layout</Button>
        </div>
      )}
      <div className="board-said" role="status">{said}</div>
      {ready ? (
        <div className={'board' + (draft ? ' edit' : '')}>
          {layout.cards.map(p => {
            const i = byId.get(p.id)
            return i && <Tile key={p.id} p={p} i={i} list={list} reload={reload} edit={!!draft} step={by => step(i, by)}
              over={id => change(l => move(l, p.id, l.cards.findIndex(x => x.id === id)))}
              size={(w, h) => change(l => resize(l, p.id, w, h))} away={() => { change(l => hide(l, p.id)); setSaid(`${i.name} is hidden`) }} />
          })}
          {layout.cards.length === 0 && <p className="board-none onbg">Every card is hidden. {draft ? 'Pick one above to show it.' : 'Press Arrange to show some.'}</p>}
        </div>
      ) : <p className="onbg">Loading…</p>}
    </>
  )
}

type TileProps = {
  p: Place; i: Item; list: System[]; reload: () => Promise<void>; edit: boolean
  step: (by: number) => void; over: (id: string) => void; size: (w: number, h: number) => void; away: () => void
}

function Tile({ p, i, list, reload, edit, step, over, size, away }: TileProps) {
  const el = useRef<HTMLElement>(null)
  const last = useRef('')
  const [held, setHeld] = useState(false)

  // Pointer events work for a mouse and a finger alike, unlike the browser's own drag and drop.
  const grab = (e: PointerEvent<HTMLElement>) => {
    if (!edit || e.button !== 0 || (e.target as Element).closest('select, button:not(.board-grip), .board-corner')) return
    // A finger anywhere but on the handle scrolls the page.
    if (e.pointerType !== 'mouse' && !(e.target as Element).closest('.board-grip')) return
    el.current!.setPointerCapture(e.pointerId)
    last.current = p.id
    setHeld(true)
  }
  const drag = (e: PointerEvent) => {
    if (!held) return
    const edge = 70
    if (e.clientY < edge) scrollBy(0, -12)
    else if (e.clientY > innerHeight - edge) scrollBy(0, 12)
    const id = document.elementFromPoint(e.clientX, e.clientY)?.closest<HTMLElement>('[data-card]')?.dataset.card
    // After a swap the pointer can rest on the card that made way. Wait until it leaves, or the two would trade places forever.
    if (!id || id === last.current) return
    last.current = id
    if (id !== p.id) over(id)
  }
  const drop = () => setHeld(false)

  const stretch = (e: PointerEvent<HTMLElement>) => {
    if (!e.currentTarget.hasPointerCapture(e.pointerId)) return
    const box = el.current!.getBoundingClientRect(), g = el.current!.parentElement!, css = getComputedStyle(g)
    const gap = parseFloat(css.columnGap), row = parseFloat(css.gridAutoRows)
    size((e.clientX - box.left + gap) / ((g.clientWidth + gap) / 12), (e.clientY - box.top + gap) / (row + gap))
  }
  const key = (e: KeyboardEvent) => {
    const by = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[e.key]
    if (!by) return
    e.preventDefault()
    step(by)
  }

  const s = i.system
  const named = sizes.findIndex(z => z.w === p.w && z.h === p.h)
  const C = i.card?.Component
  return (
    <section ref={el} data-card={p.id} className={['card tile', 'h' + Math.min(p.h, 4), p.w >= 6 ? 'wide' : '', p.h === 2 && p.w <= 4 ? 'small' : '', held ? 'held' : ''].join(' ')}
      style={{ '--w': p.w, '--w6': p.w <= 4 ? 3 : 6, '--h': p.h } as CSSProperties}
      onPointerDown={grab} onPointerMove={drag} onPointerUp={drop} onPointerCancel={drop}>
      <header><h2>{s && !edit ? <a href={'#//system/' + s.id}>{i.name}</a> : i.name}</h2><span>{s ? s.kindName : i.card?.side?.(list)}</span></header>
      <div className="tile-body" inert={edit}>{s ? <SystemBody s={s} w={p.w} h={p.h} /> : C && <C list={list} reload={reload} />}</div>
      {edit && <div className="board-tools">
        <Button className="board-grip" icon={{ path: 'M12 3v18M3 12h18M9 6l3-3 3 3M9 18l3 3 3-3M6 9l-3 3 3 3M18 9l3 3-3 3' }} title="Move" aria-label={`Move ${i.name}. Use the arrow keys.`} onKeyDown={key} />
        <select aria-label={`Size of ${i.name}`} value={named} onChange={e => { const z = sizes[+e.target.value]; size(z.w, z.h) }}>
          {named < 0 && <option value={-1}>{p.w} × {p.h}</option>}
          {sizes.map((z, n) => <option key={z.name} value={n}>{z.name}</option>)}
        </select>
        <Button icon="bad" title="Hide" aria-label={`Hide ${i.name}`} onClick={away} />
        <i className="board-corner" onPointerDown={e => { if (e.button === 0) { e.preventDefault(); e.currentTarget.setPointerCapture(e.pointerId) } }} onPointerMove={stretch} />
      </div>}
    </section>
  )
}
