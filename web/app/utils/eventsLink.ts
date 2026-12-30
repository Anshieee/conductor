/**
 * The app's one connection to the server's events (useAttention's stream), as its owner keeps it: which try is open, when the next one
 * runs, and whether the connection is lost, which the bar at the foot says (#1413). What a try is, and what is read while the stream is
 * down, are the caller's; the clock and the timer are fields a test drives.
 */

/** A drop is said once it has lasted this long, counted from when it was noticed. */
export const LOST_AFTER_MS = 5000
/** A timer this much later than it was asked for says that the machine slept: the drop's time starts over. */
export const SLEPT_MS = 2000
/** The first wait before the stream is tried again, doubled for each try that fails, up to the cap. */
export const RETRY_FIRST_MS = 1000
export const RETRY_CAP_MS = 15_000
/** Try now shows that it tries for at least this long, though a refused try ends at once. */
export const TRY_SHOWN_MS = 500

export interface EventsTry {
  signal: AbortSignal
  /** The stream answered. */
  opened: () => void
  /** Something came on it, its ping too. */
  heard: () => void
}

export interface EventsLinkHooks {
  /** One try: reads the stream to its end, and rejects or resolves when it is over; false when the server refused the token. */
  open: (t: EventsTry) => Promise<boolean>
  /** The stream ended, or did not open: what is read in its place, before the next try is timed. */
  down: () => Promise<void>
}

export class EventsLink {
  /** The connection is lost: since when nothing was heard (ms since the epoch); null while it is not, or not yet for LOST_AFTER_MS. */
  lost: number | null = null
  /** A press of Try now is being tried. */
  trying = false
  /** Called after each change of the two above. */
  changed: () => void = () => {}
  clock: () => number = () => Date.now()
  schedule: (f: () => void, ms: number) => () => void = (f, ms) => {
    const t = setTimeout(f, ms)
    return () => clearTimeout(t)
  }
  private abort: AbortController | null = null
  /** The stream is down and its next try has not begun. */
  private waiting = false
  private backoff = RETRY_FIRST_MS
  private heardAt: number | null = null
  private pressedAt = 0
  private stopRetry: (() => void) | null = null
  private stopGrace: (() => void) | null = null
  private stopShown: (() => void) | null = null

  constructor(private readonly hooks: EventsLinkHooks) {}

  /** Opens the stream anew (the first time, another token, the page to connect gone): what was said of the one before goes. */
  start(): void {
    this.stop()
    void this.run()
  }

  /** Ends the stream and says nothing of it. */
  stop(): void {
    this.abort?.abort()
    this.abort = null
    this.waiting = false
    this.heardAt = null
    this.backoff = RETRY_FIRST_MS
    this.stopRetry?.()
    this.settle()
  }

  /**
   * Tries at once, whatever is under way: the stream before ends first, so that one is open after it. A press while another's try runs
   * leaves it to answer, for LOST_AFTER_MS; one that hangs longer is replaced.
   */
  tryNow(): void {
    if (!this.abort || (this.trying && this.clock() - this.pressedAt < LOST_AFTER_MS)) return
    this.backoff = RETRY_FIRST_MS
    this.pressedAt = this.clock()
    this.stopShown?.()
    this.stopShown = null
    this.trying = true
    this.changed()
    void this.run()
  }

  /** The server answered another read: a stream that waits for its next try is tried now. */
  answered(): void {
    if (this.waiting) void this.run()
  }

  private async run(): Promise<void> {
    this.abort?.abort()
    this.stopRetry?.()
    this.stopRetry = null
    this.waiting = false
    const abort = (this.abort = new AbortController())
    const mine = () => this.abort === abort
    let taken = true
    try {
      taken = await this.hooks.open({
        signal: abort.signal,
        opened: () => {
          if (!mine()) return
          this.heardAt = this.clock()
          this.backoff = RETRY_FIRST_MS
          this.settle()
        },
        heard: () => {
          if (mine()) this.heardAt = this.clock()
        },
      })
    } catch {
      /* the hook has said why; it is a drop like any other */
    }
    if (!mine()) return
    // Refused: the server is there, and the page asks for a token.
    if (!taken) return this.settle()
    this.waiting = true
    if (this.lost === null && !this.stopGrace) this.grace(this.heardAt ?? this.clock())
    if (this.trying) this.tried()
    await this.hooks.down()
    if (!mine()) return
    this.stopRetry = this.schedule(() => void this.run(), this.backoff)
    this.backoff = Math.min(this.backoff * 2, RETRY_CAP_MS)
  }

  /** The drop's time: once it has run, the connection is lost, as of `asOf`. Run out while the machine slept, it starts over. */
  private grace(asOf: number): void {
    const from = this.clock()
    this.stopGrace = this.schedule(() => {
      if (this.clock() - from > LOST_AFTER_MS + SLEPT_MS) return this.grace(asOf)
      this.stopGrace = null
      this.lost = asOf
      this.changed()
    }, LOST_AFTER_MS)
  }

  /** The try a press asked for failed: it shows until TRY_SHOWN_MS after the press. */
  private tried(): void {
    const left = this.pressedAt + TRY_SHOWN_MS - this.clock()
    const end = () => {
      this.stopShown = null
      this.trying = false
      this.changed()
    }
    if (left <= 0) end()
    else this.stopShown = this.schedule(end, left)
  }

  /** Nothing is wrong, or nothing to say of it: no drop is timed, and the words go. */
  private settle(): void {
    this.stopGrace?.()
    this.stopGrace = null
    this.stopShown?.()
    this.stopShown = null
    if (this.lost === null && !this.trying) return
    this.lost = null
    this.trying = false
    this.changed()
  }
}
