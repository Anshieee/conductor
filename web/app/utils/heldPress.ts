// A press that moves the cursor types nothing where it lands, however long its key is held (#1285). A button is pressed at Enter's
// keydown, and the repeats of a key held are keydowns of whatever has the cursor by then: moved to a terminal, each is an Enter typed
// there. The page's own rule for a held key is answerDigit's (utils/attention.ts) and launchKey's (utils/launch.ts).

type HeldKey = Pick<KeyboardEvent, 'type' | 'code' | 'repeat'>

export interface HeldPress {
  /** The press being made moved the cursor: its key, if one is down, is used up until it is let go. */
  use: () => void
  /** Given every keydown and keyup of the page before anything else reads it: whether it is a repeat of a key used up, to be dropped. */
  drops: (e: HeldKey) => boolean
}

export function heldPress(): HeldPress {
  let down = ''
  let used = ''
  return {
    use: () => void (used = down),
    drops: (e) => {
      if (e.type === 'keydown' && e.repeat) return e.code !== '' && e.code === used
      // A fresh press of a key used up says it was let go, its keyup lost with the window's focus or not.
      if (e.code === used) used = ''
      if (e.type === 'keydown') down = e.code
      else if (e.code === down) down = ''
      return false
    },
  }
}
