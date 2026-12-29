import { blockRows, LIST_SECTIONS, type ItemRow, type ListSection, type RunBlock, type SessionRow, type SidebarItem, type SidebarModel } from './sidebar'

type Row = SessionRow | ItemRow

/**
 * The list as `was` was drawn, each row as it is `now` (#1400): under a person's hand no row changes place or grows, while its word
 * and its mark change in place at once. A row that is gone leaves at once; one that is new is not in it; one that begins to ask
 * lights up without its question (`lit`). The counts are now's. Null once the arrangement cannot be kept: a row of it is in a run's
 * block now, or out of one, or none of its rows is left. The hold ends then.
 */
export function heldRows(was: SidebarModel, now: SidebarModel): SidebarModel | null {
  /** Every row there is now, with the run's block it is in ('' for none). */
  const rows = new Map<string, { row: Row; block: string }>()
  const blocks = new Map<string, RunBlock>()
  for (const it of LIST_SECTIONS.flatMap((key) => now[key])) {
    if (it.kind !== 'run') {
      rows.set(it.id, { row: it, block: '' })
      continue
    }
    blocks.set(it.id, it)
    for (const row of [...it.members, ...it.items]) rows.set(row.id, { row, block: it.id })
  }
  let regrouped = false
  const kept = <T extends Row>(list: readonly T[], block: string): T[] =>
    list.flatMap((w) => {
      const at = rows.get(w.id)
      if (at && at.block !== block) regrouped = true
      return at?.block === block ? [lit(w, at.row) as T] : []
    })
  const place = (it: SidebarItem, section: ListSection): SidebarItem[] => {
    if (it.kind !== 'run') return kept([it], '')
    const members = kept(it.members, it.id)
    const items = kept(it.items, it.id)
    const as = blocks.get(it.id)
    return as ? [{ ...as, members, items, shows: blockRows(it, section).members.map((m) => m.id) }] : []
  }
  const out: SidebarModel = { ...now }
  for (const key of LIST_SECTIONS) out[key] = was[key].flatMap((it) => place(it, key))
  return regrouped || !LIST_SECTIONS.some((key) => out[key].length) ? null : out
}

/**
 * A held row as it is now: its question only while it is the one drawn already. One that began to ask since, or that was answered
 * and asks again (seen between, or by the answer's time alone), has its mark and its word: its words and buttons would move the rows
 * below, and put an answer under a press. (Not by the question's id: the same question takes a new one as its choices are read.)
 */
function lit(was: Row, now: Row): Row {
  if (now.kind !== 'session' || !now.prompt || was.kind !== 'session') return now
  if (was.prompt && was.session.lastAnswer?.at === now.session.lastAnswer?.at) return now
  return { ...now, prompt: undefined }
}

const MODIFIERS = new Set(['Shift', 'Control', 'Alt', 'AltGraph', 'Meta', 'CapsLock', 'NumLock', 'Fn'])

/** Whether a key pressed is typing, which ends the hold: any but a bare modifier. */
export function typed(e: Pick<KeyboardEvent, 'key'>): boolean {
  return !MODIFIERS.has(e.key)
}
