import { connect, createServer, type Server, type Socket } from 'node:net'

/**
 * A TCP proxy to a server on this machine, between it and what a spec connects to it. It can stop carrying anything either way with both
 * ends still open (`stall`) and carry again (`resume`); and it can cut every connection and refuse new ones (`cut`), the address still
 * its own, until it lets them through again (`mend`).
 */
export class Proxy {
  readonly server: Server
  private pairs: Array<[Socket, Socket]> = []
  private stalled = false
  private down = false

  constructor(port: number) {
    this.server = createServer((client) => {
      // Cut: the connection is reset as it comes, as a server that is not there refuses it.
      if (this.down) return void client.resetAndDestroy()
      const upstream = connect(port, '127.0.0.1')
      const pair: [Socket, Socket] = [client, upstream]
      const end = () => {
        client.destroy()
        upstream.destroy()
        this.pairs = this.pairs.filter((p) => p !== pair)
      }
      client.on('error', end)
      upstream.on('error', end)
      client.on('close', end)
      upstream.on('close', end)
      this.pairs.push(pair)
      if (!this.stalled) this.carry(client, upstream)
    })
  }

  listen(): Promise<number> {
    return new Promise((resolve) => this.server.listen(0, '127.0.0.1', () => resolve((this.server.address() as { port: number }).port)))
  }

  private carry(a: Socket, b: Socket) {
    a.pipe(b)
    b.pipe(a)
  }

  stall() {
    this.stalled = true
    for (const [a, b] of this.pairs) {
      a.unpipe(b)
      b.unpipe(a)
      a.pause()
      b.pause()
    }
  }

  /** Carries again; once only, since a second pipe would send everything twice. */
  resume() {
    if (!this.stalled) return
    this.stalled = false
    for (const [a, b] of this.pairs) this.carry(a, b)
  }

  cut() {
    this.down = true
    this.destroyAll()
  }

  mend() {
    this.down = false
  }

  private destroyAll() {
    for (const [a, b] of [...this.pairs]) {
      a.destroy()
      b.destroy()
    }
  }

  close() {
    this.destroyAll()
    this.server.close()
  }
}
