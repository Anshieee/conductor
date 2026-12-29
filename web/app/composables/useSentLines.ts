import { watch } from 'vue'
import type { SessionConnection } from '~/composables/useSessionConnection'
import type { PendingLineDeps } from '~/composables/usePendingLine'
import { returnLine } from '~/utils/pendingLine'

/**
 * Gives a held line back to the window that wrote it when its chat moves to the terminal (issue 1382): the line was never sent, and its
 * text goes into this window's box, never into the terminal. The window knows its lines by the entry the owner named for each of its
 * own submits (`submit_entry`, by the request's id: PendingLines.sent); no text is compared. A line that was sent, or that someone took
 * back, is forgotten.
 */
export function useSentLines(conn: SessionConnection, d: Pick<PendingLineDeps, 'lines' | 'key' | 'drafts' | 'own'>): void {
  watch(
    [() => conn.transcriptVersion.value, () => conn.way.value, () => conn.moving.value, () => conn.welcome.value, () => d.lines.sentOf(d.key()).length],
    () => {
      if (!conn.welcome.value) return
      const id = d.key()
      const lines = d.lines.sentOf(id)
      if (!lines.length) return
      const states = new Map(conn.transcript.list().map((e) => [e.seq, e.state]))
      // Withdrawn while the chat moves, or not seen sent before its session was in the terminal. A line still held as the move begins
      // waits for the owner's word: a move that goes no further leaves it held.
      const there = conn.way.value === 'terminal'
      for (const l of lines) {
        const state = states.get(l.seq) ?? l.state
        if ((state === 'withdrawn' && (there || conn.moving.value)) || (state === 'held' && there)) {
          d.lines.dropSent(id, l.seq)
          returnLine(d.drafts, d.own, id, l)
        } else if (!there && (state === 'held' || state === 'queued')) d.lines.sawSent(id, l.seq, state)
        else d.lines.dropSent(id, l.seq)
      }
    },
    { immediate: true },
  )
}
