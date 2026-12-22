import { createContext, type ReactNode, useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { useSearchParams } from 'react-router-dom'
import { API_BASE, apiReceipts, dataMode, type Receipt, seedReceipts } from '@/usage/data/catalog'
import { makeReceipt } from '@/usage/data/mock'
import { type EventStream, openEventStream } from './event-stream'

// The usage pages' shared state: one time range across pages, density, and
// the live receipt stream.

export type TimeRange = '15m' | '1h' | '6h' | '24h' | '7d' | '30d'
export const timeRanges: { value: TimeRange; label: string }[] = [
  { value: '15m', label: 'Last 15 minutes' },
  { value: '1h', label: 'Last 1 hour' },
  { value: '6h', label: 'Last 6 hours' },
  { value: '24h', label: 'Last 24 hours' },
  { value: '7d', label: 'Last 7 days' },
  { value: '30d', label: 'Last 30 days' },
]

export type Density = 'comfortable' | 'compact' | 'dense'

function usePersisted<T extends string>(key: string, initial: T): [T, (v: T) => void] {
  const [value, setValue] = useState<T>(() => {
    try {
      return (localStorage.getItem(key) as T) ?? initial
    } catch {
      return initial
    }
  })
  const set = useCallback(
    (v: T) => {
      setValue(v)
      try {
        localStorage.setItem(key, v)
      } catch {
        /* storage unavailable */
      }
    },
    [key],
  )
  return [value, set]
}

// ---- receipt stream store ------------------------------------------------

type Listener = () => void

/** What a narrowed stream hands back: see ReceiptStream.tail. */
interface Tailer {
  onReceipts: (batch: Receipt[]) => void
  onDropped: (count: number) => void
}

/**
 * The stream's "sampling" event (backpressure): above the server's
 * threshold of matching requests a second, it sends 1 in `oneIn` of them.
 * Null while it sends everything.
 */
export interface StreamSampling {
  oneIn: number
  ratePerSec: number
  thresholdPerSec: number
}

class ReceiptStream {
  private rows: Receipt[] = seedReceipts
  private listeners = new Set<Listener>()
  private started = false
  /** Stopped at least once, so the rows may miss receipts. */
  private stopped = false
  private simTimer: number | undefined
  byId = new Map<string, Receipt>(seedReceipts.map((r) => [r.id, r]))

  subscribe = (l: Listener) => {
    this.listeners.add(l)
    this.start()
    return () => {
      this.listeners.delete(l)
      this.stopIfUnused()
    }
  }

  getSnapshot = () => this.rows

  /** Whether the tab's stream is sampled now; see StreamSampling. */
  sampling: StreamSampling | null = null
  getSampling = () => this.sampling
  // Its own listeners: a page reading only this mustn't re-render per receipt.
  private samplingListeners = new Set<Listener>()
  subscribeSampling = (l: Listener) => {
    this.samplingListeners.add(l)
    return () => {
      this.samplingListeners.delete(l)
    }
  }

  private setSampling(s: StreamSampling | null) {
    if (s?.oneIn === this.sampling?.oneIn && s?.ratePerSec === this.sampling?.ratePerSec) return
    this.sampling = s
    for (const l of this.samplingListeners) l()
  }

  private start() {
    if (this.started) return
    this.started = true
    if (dataMode !== 'api') {
      this.simulate()
      return
    }
    if (this.stopped) void this.catchUp()
    this.connect()
  }

  /**
   * Closes the stream once nothing reads it, such as after leaving /usage: it
   * carries everyone's receipts. The next reader opens it again. Checked in a
   * microtask, since a page change drops one reader and adds another at once.
   */
  private stopIfUnused() {
    queueMicrotask(() => {
      if (!this.started || this.tailer || this.listeners.size) return
      this.started = false
      this.stopped = true
      this.flush()
      this.es?.close()
      this.es = undefined
      this.query = ''
      window.clearTimeout(this.simTimer)
      this.setSampling(null)
    })
  }

  /** Loads the newest receipts after a stop, in place of the rows from before the gap. */
  private async catchUp() {
    try {
      const { rows: page } = await apiReceipts<Receipt>('/receipts?limit=240')
      const oldest = page.at(-1)?.ts
      if (oldest === undefined) return
      const fetched = new Set(page.map((r) => r.id))
      // The stream may have settled a receipt the page still has in flight.
      const live = new Map(this.rows.filter((r) => !r.inFlight).map((r) => [r.id, r]))
      for (const r of page) this.remember(live.get(r.id) ?? r)
      this.rows = [...this.rows.filter((r) => r.ts >= oldest && !fetched.has(r.id)), ...page.map((r) => live.get(r.id) ?? r)]
        .sort((a, b) => b.ts - a.ts)
        .slice(0, 600)
      this.emit()
    } catch {
      // The rows from before stay, and the stream adds to them.
    }
  }

  private emit() {
    for (const l of this.listeners) l()
  }

  // Live receipts from GET /stream/traffic. The same id
  // arrives twice for streamed requests: in flight, then settled. The stream
  // reconnects on its own after a drop.
  // Applied in batches, so a burst costs one render per flush.
  //
  // A tab holds one connection. Browsers allow six per host over HTTP/1.1,
  // and one stream per surface used them up across a few tabs, so every
  // later request hung. While Traffic is open it narrows this stream to its
  // filters (the server still filters) and takes each batch through tail().
  private es: EventStream | undefined
  private query = ''
  private tailer: Tailer | null = null
  private queue: Receipt[] = []
  private timer: number | undefined

  private connect() {
    this.es?.close()
    this.flush()
    this.es = openEventStream(`${API_BASE}/stream/traffic${this.query ? `?${this.query}` : ''}`, {
      open: () => this.setSampling(null),
      event: (name, data) => {
        if (name === 'receipt') {
          this.queue.push(JSON.parse(data) as Receipt)
          this.timer ??= window.setTimeout(() => this.flush(), 250)
        } else if (name === 'dropped') {
          const { count } = JSON.parse(data) as { count: number }
          this.tailer?.onDropped(count)
        } else if (name === 'sampling') {
          const n = JSON.parse(data) as StreamSampling
          this.setSampling(n.oneIn > 1 ? n : null)
        }
      },
    })
    // A new connection starts unsampled; the server says if that changes.
    this.setSampling(null)
  }

  private flush() {
    window.clearTimeout(this.timer)
    this.timer = undefined
    const batch = this.queue
    if (!batch.length) return
    this.queue = []
    this.upsertMany(batch)
    this.tailer?.onReceipts(batch)
  }

  /**
   * Narrows the tab's stream to `query` (the /stream/traffic filters) and
   * hands each batch to `t` until the returned function is called, which
   * widens it again. One tailer at a time: a newer one replaces the older.
   */
  tail(query: string, t: Tailer) {
    if (dataMode !== 'api') return () => {}
    this.flush()
    this.tailer = t
    const reconnect = this.started && query !== this.query
    this.query = query
    if (reconnect) this.connect()
    else this.start()
    return () => {
      if (this.tailer !== t) return
      this.flush()
      this.tailer = null
      // A filter change untails and tails again in one commit; don't open
      // an unfiltered stream in between.
      queueMicrotask(() => {
        if (this.tailer || !this.listeners.size || !this.query) return
        this.query = ''
        this.connect()
      })
      this.stopIfUnused()
    }
  }

  /** Keeps a receipt fetched elsewhere (the Traffic list) for the drawer, without re-rendering. */
  remember(r: Receipt) {
    this.byId.delete(r.id)
    this.byId.set(r.id, r)
    // Oldest first in insertion order.
    if (this.byId.size > 20_000) this.byId.delete(this.byId.keys().next().value!)
  }

  private simulate() {
    const tick = () => {
      const streaming = Math.random() < 0.35
      const r = makeReceipt(Date.now(), Math.random, { inFlight: streaming })
      this.upsert(r)
      if (streaming) {
        // Tokens arrive last: settle the row in place when the stream ends.
        window.setTimeout(() => {
          const cur = this.byId.get(r.id)
          if (cur) this.upsert({ ...cur, inFlight: false })
        }, 1800 + Math.random() * 2600)
      }
      this.simTimer = window.setTimeout(tick, 700 + Math.random() * 1400)
    }
    this.simTimer = window.setTimeout(tick, 900)
  }

  private upsert(r: Receipt) {
    this.upsertMany([r])
  }

  private upsertMany(batch: Receipt[]) {
    // Known means in the live rows: byId also holds receipts loaded elsewhere
    // (Traffic pages, deep links), and it is capped.
    const known = new Set(this.rows.map((r) => r.id))
    const settled = new Map<string, Receipt>()
    const fresh: Receipt[] = []
    for (const r of batch) {
      if (known.has(r.id) || settled.has(r.id)) settled.set(r.id, r)
      else fresh.push(r)
      this.remember(r)
    }
    // A receipt that arrived and settled in the same batch is new, in its settled form.
    const newRows = fresh.map((r) => settled.get(r.id) ?? r).reverse()
    for (const r of newRows) settled.delete(r.id)
    const rows = settled.size ? this.rows.map((x) => settled.get(x.id) ?? x) : this.rows
    this.rows = newRows.length ? [...newRows, ...rows].slice(0, 600) : rows
    this.emit()
  }
}

export const receiptStream = new ReceiptStream()

export function useReceipts() {
  return useSyncExternalStore(receiptStream.subscribe, receiptStream.getSnapshot)
}

// ---- context -------------------------------------------------------------

interface AppState {
  range: TimeRange
  setRange: (r: TimeRange) => void
  density: Density
  setDensity: (d: Density) => void
  openReceipt: (id: string) => void
  closeReceipt: () => void
  receiptId: string | null
  paletteOpen: boolean
  setPaletteOpen: (o: boolean) => void
}

const Ctx = createContext<AppState | null>(null)

export function AppStateProvider({ children }: { children: ReactNode }) {
  const [range, setRange] = usePersisted<TimeRange>('gw:range', '24h')
  const [density, setDensity] = usePersisted<Density>('gw:density', 'dense')
  const [params, setParams] = useSearchParams()
  const [paletteOpen, setPaletteOpen] = useState(false)
  const paramsRef = useRef(params)
  paramsRef.current = params

  // A shared link carries its range (?range=24h). It wins over the saved one,
  // then leaves the URL so the picker stays the one source of truth.
  const urlRange = params.get('range')
  useEffect(() => {
    if (!urlRange) return
    if (timeRanges.some((t) => t.value === urlRange)) setRange(urlRange as TimeRange)
    const next = new URLSearchParams(paramsRef.current)
    next.delete('range')
    setParams(next, { replace: true })
  }, [urlRange, setRange, setParams])

  // Receipt drawer is deep-linkable: ?receipt=<id>
  const receiptId = params.get('receipt')
  const openReceipt = useCallback(
    (id: string) => {
      const next = new URLSearchParams(paramsRef.current)
      next.set('receipt', id)
      setParams(next)
    },
    [setParams],
  )
  const closeReceipt = useCallback(() => {
    const next = new URLSearchParams(paramsRef.current)
    next.delete('receipt')
    setParams(next)
  }, [setParams])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        setPaletteOpen(true)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const value = useMemo(
    () => ({
      range,
      setRange,
      density,
      setDensity,
      openReceipt,
      closeReceipt,
      receiptId,
      paletteOpen,
      setPaletteOpen,
    }),
    [range, setRange, density, setDensity, openReceipt, closeReceipt, receiptId, paletteOpen],
  )
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>
}

export function useApp() {
  const v = useContext(Ctx)
  if (!v) throw new Error('useApp must be used within AppStateProvider')
  return v
}

const rangeMinutes: Record<TimeRange, number> = { '15m': 15, '1h': 60, '6h': 360, '24h': 1440, '7d': 10_080, '30d': 43_200 }
export const rangeMs = (r: TimeRange) => rangeMinutes[r] * 60_000

export function rangeLabel(r: TimeRange) {
  return timeRanges.find((x) => x.value === r)?.label.replace('Last ', 'last ') ?? r
}
