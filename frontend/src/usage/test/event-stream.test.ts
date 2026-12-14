import { describe, expect, it } from 'vitest'
import { readEvents } from '@/usage/state/event-stream'

/** A body that arrives in the given chunks. */
function body(...chunks: string[]): ReadableStream<Uint8Array> {
  const enc = new TextEncoder()
  return new ReadableStream({
    start(c) {
      for (const chunk of chunks) c.enqueue(enc.encode(chunk))
      c.close()
    },
  })
}

async function events(...chunks: string[]) {
  const got: [string, string][] = []
  await readEvents(body(...chunks), (name, data) => got.push([name, data]))
  return got
}

describe('readEvents', () => {
  it('reads named events and their data', async () => {
    expect(await events('event: receipt\ndata: {"id":"a"}\n\nevent: dropped\ndata: {"count":2}\n\n')).toEqual([
      ['receipt', '{"id":"a"}'],
      ['dropped', '{"count":2}'],
    ])
  })

  it('joins an event split across chunks, even inside a line', async () => {
    expect(await events('event: rec', 'eipt\ndata: {"id"', ':"a"}\n', '\n')).toEqual([['receipt', '{"id":"a"}']])
  })

  it('names an event with no event line "message", and joins data lines', async () => {
    expect(await events('data: one\ndata: two\n\n')).toEqual([['message', 'one\ntwo']])
  })

  it('skips comments and events with no data, and takes CRLF line ends', async () => {
    expect(await events(': keep-alive\n\nevent: ping\n\nevent: receipt\r\ndata: x\r\n\r\n')).toEqual([['receipt', 'x']])
  })

  it('drops an event the stream ended in the middle of', async () => {
    expect(await events('event: receipt\ndata: x\n')).toEqual([])
  })
})
