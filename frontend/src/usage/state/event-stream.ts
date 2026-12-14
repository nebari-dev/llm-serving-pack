import { authFetch } from '@/lib/api'

// A server-sent event stream read with fetch. The browser's EventSource
// cannot send an Authorization header, and the usage API takes the signed-in
// person's token there.

export interface EventStream {
  close: () => void
}

interface Handlers {
  /** The stream connected, the first time or again after a drop. */
  open?: () => void
  /** One event: its `event:` name ("message" when it has none) and its data. */
  event: (name: string, data: string) => void
}

const FIRST_RETRY_MS = 1_000
const MAX_RETRY_MS = 30_000

/**
 * Opens `url` and calls `on.event` for each event until close(). A dropped or
 * refused connection is tried again, waiting longer each time, as EventSource
 * does.
 */
export function openEventStream(url: string, on: Handlers): EventStream {
  const ctl = new AbortController()
  const run = async () => {
    let retry = FIRST_RETRY_MS
    while (!ctl.signal.aborted) {
      try {
        const res = await authFetch(url, { headers: { Accept: 'text/event-stream' }, signal: ctl.signal })
        if (res.ok && res.body) {
          on.open?.()
          retry = FIRST_RETRY_MS
          await readEvents(res.body, on.event)
        }
      } catch {
        // Dropped, refused or closed: the loop decides which.
      }
      if (ctl.signal.aborted) return
      await new Promise((r) => setTimeout(r, retry))
      retry = Math.min(retry * 2, MAX_RETRY_MS)
    }
  }
  void run()
  return { close: () => ctl.abort() }
}

/** Parses an event stream body, calling `onEvent` per event, until it ends. */
export async function readEvents(body: ReadableStream<Uint8Array>, onEvent: Handlers['event']): Promise<void> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  let name = 'message'
  let data: string[] = []
  const line = (l: string) => {
    if (l === '') {
      // A blank line ends the event; one with no data is dropped.
      if (data.length) onEvent(name, data.join('\n'))
      name = 'message'
      data = []
      return
    }
    if (l.startsWith(':')) return // a comment, such as a keep-alive
    const colon = l.indexOf(':')
    const field = colon < 0 ? l : l.slice(0, colon)
    const value = colon < 0 ? '' : l.slice(colon + 1).replace(/^ /, '')
    if (field === 'event') name = value
    else if (field === 'data') data.push(value)
  }
  for (;;) {
    const { value, done } = await reader.read()
    if (done) return
    pending += decoder.decode(value, { stream: true })
    const lines = pending.split('\n')
    pending = lines.pop() ?? ''
    for (const l of lines) line(l.endsWith('\r') ? l.slice(0, -1) : l)
  }
}
