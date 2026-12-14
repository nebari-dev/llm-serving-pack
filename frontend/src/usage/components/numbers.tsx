import { cn } from '@/lib/utils'
import { microMoney, money, tokens } from '@/usage/lib/format'

// Money / TokenCount / Duration: tabular numerals, monospace, consistent
// precision within a column. Unknown values (in flight, or a receipt with no
// cost) render as a reserved placeholder so rows never change width when they
// settle.

type NumProps = { className?: string; unknown?: boolean }

const base = 'num font-mono whitespace-nowrap'

export function Unknown({ className, label }: { className?: string; label: string }) {
  return (
    <span className={cn(base, 'text-muted-foreground', className)} aria-label={label}>
      -
    </span>
  )
}

export function Money({
  value,
  precision = 'cents',
  className,
  unknown,
}: NumProps & { value: number | null; precision?: 'cents' | 'micro' | 'whole' }) {
  if (unknown) return <Unknown className={className} label="cost pending" />
  // null is no price: unknown, never shown as $0.
  if (value === null)
    return (
      <span className={cn(base, 'text-muted-foreground', className)} title="No price for this model on this backend yet, so it isn't counted in spend.">
        No price
      </span>
    )
  const text = precision === 'micro' ? microMoney(value) : money(value, precision === 'whole' ? 0 : 2)
  return <span className={cn(base, className)}>{text}</span>
}

export function TokenCount({ value, className, unknown, exact }: NumProps & { value: number; exact?: boolean }) {
  if (unknown) return <Unknown className={className} label="tokens pending" />
  return (
    <span className={cn(base, className)} title={`${value.toLocaleString()} tokens`}>
      {exact ? value.toLocaleString('en-US') : tokens(value)}
    </span>
  )
}

export function Duration({ ms, className, unknown }: NumProps & { ms: number }) {
  if (unknown) return <Unknown className={className} label="duration pending" />
  const text = ms >= 10_000 ? `${(ms / 1000).toFixed(1)}s` : `${Math.round(ms).toLocaleString('en-US')}ms`
  return <span className={cn(base, className)}>{text}</span>
}

export function Mono({ children, className }: { children: React.ReactNode; className?: string }) {
  return <span className={cn('font-mono text-[0.8125rem]', className)}>{children}</span>
}

/** Trend delta, e.g. "+12.4%". `goodWhen` decides the tone; color is never the only signal. */
export function Delta({ pct, goodWhen = 'down', className }: { pct: number; goodWhen?: 'up' | 'down'; className?: string }) {
  const up = pct >= 0
  const good = goodWhen === 'up' ? up : !up
  return (
    <span className={cn(base, 'text-xs', good ? 'text-v-allowed-fg' : 'text-v-blocked-fg', className)}>
      {up ? '▲' : '▼'} {Math.abs(pct).toFixed(1)}%
    </span>
  )
}
