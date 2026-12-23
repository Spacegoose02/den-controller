import type { ComponentType } from 'react'
import type { System } from './api'
import type { IconName } from './ui'

/** A page in the menu. Put it in pages/<Name>.tsx and export it as `page`. */
export type Page = {
  id: string // its address is #/<id>
  name: string // one word, because it also sits in the phone's menu
  icon: IconName | { path: string } // or the path of a 24 by 24 stroke icon
  order: number // Systems is 0, Updates 50, Activity 80, Themes 90, Settings 100
  /** path holds what follows the id in the address, split at slashes. */
  Component: ComponentType<{ path: string[] }>
}

/** A card on a system's own page. Put it in system/<Name>.tsx and export it as `section`. */
export type Section = {
  order: number // guests are 0, Controls 50, Storage 100
  shows: (s: System) => boolean
  Component: ComponentType<{ s: System; reload: () => Promise<void> }>
}

/** A card on the Settings page. Put it in settings/<Name>.tsx and export it as `setting`. */
export type Setting = { order: number; Component: ComponentType }

const sorted = <T extends { order: number }>(l: T[]) => l.sort((a, b) => a.order - b.order)
export const pages = sorted(Object.values(import.meta.glob<Page>('./pages/*.tsx', { eager: true, import: 'page' })))
export const sections = sorted(Object.values(import.meta.glob<Section>('./system/*.tsx', { eager: true, import: 'section' })))
export const settings = sorted(Object.values(import.meta.glob<Setting>('./settings/*.tsx', { eager: true, import: 'setting' })))
