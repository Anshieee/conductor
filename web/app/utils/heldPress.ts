// A press that moves the cursor types nothing where it lands, however long its key is held (#1285). A button is pressed at Enter's
// keydown, and the repeats of a key held are keydowns of whatever has the cursor by then: moved to a terminal, each is an Enter typed
// there. The page's own rule for a held key is answerDigit's (utils/attention.ts) and launchKey's (utils/launch.ts).

type HeldKey = Pick<KeyboardEvent, 'type' | 'code' | 'repeat'>

export interface HeldPress {
  /** The press being made moved the cursor: each key down is used up until it is let go itself, whatever is pressed meanwhile. */
  use: () => void
  /** Given every keydown and keyup of the page before anything else reads it: whether it is a repeat of a key used up, to be dropped. */
  drops: (e: HeldKey) => boolean
}

export function heldPress(): HeldPress {
  const down = new Set<string>()
  const used = new Set<string>()
  return {
    use: () => down.forEach((code) => used.add(code)),
    drops: (e) => {
      if (e.type === 'keydown' && e.repeat) return used.has(e.code)
      // A fresh press of a key used up says it was let go, its keyup lost with the window's focus or not.
      used.delete(e.code)
      if (e.type === 'keydown' && e.code) down.add(e.code)
      else down.delete(e.code)
      return false
    },
  }
}
