import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

// The page and the board on it (#1432), read as text: what the board may not reach for, and what its page holds.
const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8')
const board = read('./SessionBoard.vue')

describe("a session's board", () => {
  it('looks for its own elements in itself, never in the whole page', () => {
    expect(board).not.toContain('document.querySelector')
    expect(read('./EditorArea.vue')).not.toContain('document.querySelector')
  })
})
