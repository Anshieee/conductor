import type { ActivityEntry } from '~/utils/protocol'

/** What the workbench offers when a session formed a crew (POST /api/sessions/{id}/crew): the ticket whose plan waits for a person, and where Open goes. */
export interface FormedCrew {
  title: string
  /** The ticket's path on this workbench, from the entry's URL. */
  path: string
}

const FORMED = /^planned ([A-Z][A-Z0-9]*-[0-9]+) for a crew$/

/**
 * The offer for a `link` entry that says "planned <ticket> for a crew": the
 * agent handed work to a crew, and nothing starts before a person approves
 * the ticket's plan. The URL is the server's; only its path is navigated
 * to, so a workbench served under another host still opens its own page.
 * Any other entry, or one whose URL is not that ticket's, gives nothing.
 */
export function formedCrew(sessionName: string, entry: ActivityEntry): FormedCrew | null {
  if (entry.type !== 'link' || !entry.message || !entry.url) return null
  const m = FORMED.exec(entry.message)
  if (!m) return null
  let path: string
  try {
    path = new URL(entry.url).pathname
  } catch {
    return null
  }
  if (path !== `/dispatch/${m[1]!.replace('-', '/')}`) return null
  return { title: `${sessionName} planned ${m[1]} for a crew`, path }
}
