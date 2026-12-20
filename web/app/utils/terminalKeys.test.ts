import { describe, expect, it } from 'vitest'
import { escapeEmission, namedEscape, NEWLINE_IN_PROMPT, newlineChord, type EscapeNaming } from './terminalKeys'

const key = (k: string, mods: Partial<Pick<KeyboardEvent, 'shiftKey' | 'ctrlKey' | 'altKey' | 'metaKey'>> = {}) => ({ key: k, shiftKey: false, ctrlKey: false, altKey: false, metaKey: false, ...mods })

describe('the newline chord', () => {
  it('is Shift+Enter or Ctrl+Enter, with neither Alt nor Meta', () => {
    expect(newlineChord(key('Enter', { shiftKey: true }))).toBe(true)
    expect(newlineChord(key('Enter', { ctrlKey: true }))).toBe(true)
    expect(newlineChord(key('Enter', { shiftKey: true, ctrlKey: true }))).toBe(true)
    expect(newlineChord(key('Enter'))).toBe(false)
    expect(newlineChord(key('Enter', { altKey: true }))).toBe(false)
    expect(newlineChord(key('Enter', { metaKey: true }))).toBe(false)
    expect(newlineChord(key('Enter', { shiftKey: true, metaKey: true }))).toBe(false)
    expect(newlineChord(key('a', { shiftKey: true }))).toBe(false)
  })

  it('sends ESC CR, what Claude Code and Codex read as a newline', () => {
    expect(NEWLINE_IN_PROMPT).toBe('\u001b\r')
  })
})

const down = (k: string, mods: Partial<KeyboardEvent> = {}) =>
  ({ type: 'keydown', key: k, shiftKey: false, ctrlKey: false, altKey: false, metaKey: false, isComposing: false, keyCode: k === 'Escape' ? 27 : 0, ...mods }) as Pick<
    KeyboardEvent,
    'type' | 'key' | 'altKey' | 'ctrlKey' | 'metaKey' | 'shiftKey' | 'isComposing' | 'keyCode'
  >
const opening: EscapeNaming = { escapeKey: true, opens: true, fresh: false, controls: true, readOnly: false }
// A terminal that does not open in Chat, still fresh (issue 1282): its first key, an Escape too, ends the fact.
const fresh: EscapeNaming = { ...opening, opens: false, fresh: true }

describe('a standalone Escape named', () => {
  it('is Escape alone, on a controlling, writable terminal of a session that opens in Chat whose owner takes it', () => {
    expect(namedEscape(down('Escape'), opening)).toBe(true)
    for (const mods of [{ altKey: true }, { ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { isComposing: true }, { keyCode: 229 }, { type: 'keyup' }]) {
      expect(namedEscape(down('Escape', mods), opening)).toBe(false)
    }
    expect(namedEscape(down('Enter'), opening)).toBe(false)
    expect(namedEscape(down(' '), opening)).toBe(false)
  })

  it('is named in a terminal still fresh that does not open in Chat, as in one that opens in Chat', () => {
    expect(namedEscape(down('Escape'), fresh)).toBe(true)
    for (const mods of [{ altKey: true }, { ctrlKey: true }, { metaKey: true }, { shiftKey: true }, { isComposing: true }, { keyCode: 229 }, { type: 'keyup' }]) {
      expect(namedEscape(down('Escape', mods), fresh)).toBe(false)
    }
    expect(namedEscape(down('Enter'), fresh)).toBe(false)
  })

  it('is never named in an ordinary terminal, a read-only or a view one, or to an owner that does not take it', () => {
    for (const s of [
      { ...opening, opens: false },
      { ...opening, escapeKey: false },
      { ...opening, controls: false },
      { ...opening, readOnly: true },
      { ...fresh, fresh: false },
      { ...fresh, escapeKey: false },
      { ...fresh, controls: false },
      { ...fresh, readOnly: true },
    ]) {
      expect(namedEscape(down('Escape'), s)).toBe(false)
    }
  })

  it('names only the byte the terminal emits for it while marked: anything else, or that byte unmarked, goes as INPUT', () => {
    expect(escapeEmission(true, '\u001b')).toBe('key')
    expect(escapeEmission(false, '\u001b')).toBe('input')
    // A composition flushed before the Escape, an Alt chord, a report: never the key.
    expect(escapeEmission(true, 'ü')).toBe('input')
    expect(escapeEmission(true, '\u001ba')).toBe('input')
    expect(escapeEmission(true, '\u001b[12;40R')).toBe('input')
  })
})
