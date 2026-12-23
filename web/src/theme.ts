import list from './themes/themes.json'

export type Theme = { id: string; name: string; group: string; scheme: string; note: string }
export const themes: Theme[] = list
export const defaultTheme = 'reactor-core'

// Kept per device, so a phone and a desktop can look different.
const get = (k: string) => { try { return localStorage.getItem(k) } catch { return null } }
const set = (k: string, v: string) => { try { localStorage.setItem(k, v) } catch { /* private window */ } }

export const currentTheme = () => {
  const t = get('den.theme')
  return themes.some(x => x.id === t) ? t! : defaultTheme
}
export const effectsOn = () => get('den.effects') !== 'off'

export function applyTheme(id = currentTheme(), effects = effectsOn()) {
  const root = document.documentElement
  root.dataset.themeId = id
  root.dataset.effects = effects ? 'on' : 'off'
  const bar = getComputedStyle(root).getPropertyValue('--bg-2').trim()
  if (bar) document.querySelector('meta[name=theme-color]')?.setAttribute('content', bar)
}
export function chooseTheme(id: string) { set('den.theme', id); applyTheme() }
export function chooseEffects(on: boolean) { set('den.effects', on ? 'on' : 'off'); applyTheme() }
