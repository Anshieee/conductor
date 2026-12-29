import { blockRows, LIST_SECTIONS, type ListSection, type RunBlock, type SidebarItem, type SidebarModel } from './sidebar'

/**
 * The list as `was` arranged it, each row drawn as it is `now` (#1400): under a person's hand no row changes place, while its words
 * and its mark change in place at once. A row that is gone leaves at once; one that is new is not in it. The counts are now's.
 */
export function heldRows(was: SidebarModel, now: SidebarModel): SidebarModel {
  const items = new Map<string, SidebarItem>()
  for (const key of LIST_SECTIONS) for (const it of now[key]) items.set(it.id, it)
  const place = (it: SidebarItem, section: ListSection): SidebarItem[] => {
    const as = items.get(it.id)
    if (!as) return []
    if (it.kind !== 'run' || as.kind !== 'run') return [as]
    const members = new Map(as.members.map((m) => [m.id, m]))
    const waits = new Map(as.items.map((i) => [i.id, i]))
    const held: RunBlock = {
      ...as,
      members: it.members.map((m) => members.get(m.id)).filter((m) => m !== undefined),
      items: it.items.map((i) => waits.get(i.id)).filter((i) => i !== undefined),
      shows: blockRows(it, section).members.map((m) => m.id),
    }
    return [held]
  }
  const out: SidebarModel = { ...now }
  for (const key of LIST_SECTIONS) out[key] = was[key].flatMap((it) => place(it, key))
  return out
}

const MODIFIERS = new Set(['Shift', 'Control', 'Alt', 'AltGraph', 'Meta', 'CapsLock', 'NumLock', 'Fn'])

/** Whether a key pressed is typing, which ends the hold: any but a bare modifier. */
export function typed(e: Pick<KeyboardEvent, 'key'>): boolean {
  return !MODIFIERS.has(e.key)
}
