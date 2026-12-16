import { CodeBlock } from '@/components/CodeBlock/CodeBlock'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Money, TokenCount } from '@/usage/components/numbers'
import { EmptyState, PageHeader, Section } from '@/usage/components/page'
import { type Pricing, type PricingModel, type PricingRate, dataMode, seedPricing } from '@/usage/data/catalog'
import { int } from '@/usage/lib/format'
import { useLive } from '@/usage/state/live'

// Pricing: which models served in the last 30 days have no price, how to give
// them one, and the price OpenMeter applies to the rest.

const empty: Pricing = { from: 0, to: 0, models: [] }

export function PricingPage() {
  const { data, loaded } = useLive<Pricing>(dataMode === 'api' ? '/pricing' : null, dataMode === 'api' ? empty : seedPricing)
  const unpriced = data.models.filter((m) => m.unpriced > 0)
  const priced = data.models.filter((m) => m.price)

  return (
    <div className="flex flex-col">
      <PageHeader
        title="Pricing"
        description="The price OpenMeter applies to each model the gateway served in the last 30 days. Requests to a model with no price add nothing to spend or to anyone's spend limit."
      />

      <Section
        id="no-price"
        title="No price"
        description={loaded && unpriced.length ? `${unpriced.length} ${unpriced.length === 1 ? 'model has' : 'models have'} requests with no price. Each says what would price it.` : undefined}
      >
        {!loaded ? (
          <Skeleton className="h-24 w-full" />
        ) : unpriced.length ? (
          <ul className="flex flex-col gap-4">
            {unpriced.map((m) => (
              <Unpriced key={`${m.resource}/${m.model}`} m={m} />
            ))}
          </ul>
        ) : (
          <p className="text-sm text-muted-foreground">Every model served in the last 30 days has a price.</p>
        )}
      </Section>

      <Section id="prices" title="Prices" description="USD per million tokens. A manual price comes from the chart's openmeter.prices and wins over a synced one.">
        {!loaded ? (
          <Skeleton className="h-40 w-full" />
        ) : priced.length ? (
          <Table aria-label="Model prices">
            <TableHeader>
              <TableRow>
                <TableHead className="min-w-60">Model</TableHead>
                <TableHead className="text-right">Input</TableHead>
                <TableHead className="text-right">Output</TableHead>
                <TableHead className="hidden text-right lg:table-cell">Cache read</TableHead>
                <TableHead>Source</TableHead>
                <TableHead className="text-right">Requests</TableHead>
                <TableHead className="hidden text-right lg:table-cell">Tokens</TableHead>
                <TableHead className="text-right">Spend</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {priced.map((m) => (
                <PriceRow key={`${m.resource}/${m.model}`} m={m} price={m.price as PricingRate} />
              ))}
            </TableBody>
          </Table>
        ) : (
          <EmptyState title="No model served in the last 30 days has a price." />
        )}
      </Section>
    </div>
  )
}

function ModelName({ m }: { m: PricingModel }) {
  return (
    <>
      <div className="font-mono text-[0.8125rem] font-medium break-all">{m.model}</div>
      <div className="text-xs text-muted-foreground">
        {m.resource}
        {m.provider && <> · priced as {m.provider}</>}
      </div>
    </>
  )
}

function PriceRow({ m, price }: { m: PricingModel; price: PricingRate }) {
  const rate = (v: number | undefined) => (v === undefined ? <span className="text-muted-foreground">-</span> : <Money value={v} />)
  return (
    <TableRow>
      <TableCell className="min-w-60 py-2">
        <ModelName m={m} />
      </TableCell>
      <TableCell className="py-2 text-right">{rate(price.perMillionUsd.input)}</TableCell>
      <TableCell className="py-2 text-right">{rate(price.perMillionUsd.output)}</TableCell>
      <TableCell className="hidden py-2 text-right lg:table-cell">{rate(price.perMillionUsd.cache_read)}</TableCell>
      <TableCell className="py-2 text-sm whitespace-nowrap">
        {price.source === 'manual' ? 'Manual' : 'Synced'}
        <div className="text-xs text-muted-foreground">since {day(price.effectiveFrom)}</div>
      </TableCell>
      <TableCell className="num py-2 text-right font-mono">{int(m.requests)}</TableCell>
      <TableCell className="hidden py-2 text-right lg:table-cell">
        <TokenCount value={m.tokens} />
      </TableCell>
      <TableCell className="py-2 text-right">
        <Money value={m.spendUsd} />
        {!!m.unpriced && <div className="text-xs text-muted-foreground">+ {int(m.unpriced)} no price</div>}
      </TableCell>
    </TableRow>
  )
}

function Unpriced({ m }: { m: PricingModel }) {
  const noFeature = m.reason === 'no_feature'
  return (
    <li className="rounded-md border border-border bg-card p-4">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <ModelName m={m} />
        </div>
        <div className="text-right text-sm">
          <span className="num font-mono font-medium">{int(m.unpriced)}</span> of {int(m.requests)} requests with no price
        </div>
      </div>
      <p className="mt-3 text-sm">
        {noFeature ? (
          <>
            The model resource <span className="font-mono">{m.resource}</span> has no priced feature, so none of its models can be priced. Add it to the chart's{' '}
            <span className="font-mono">openmeter.modelResources</span> with the provider whose prices apply:
          </>
        ) : m.price ? (
          <>
            The price for <span className="font-mono">{m.model}</span> under <span className="font-mono">{m.provider}</span> has no rate for a token type this model used. Set a manual price with every rate in the chart's{' '}
            <span className="font-mono">openmeter.prices</span>:
          </>
        ) : (
          <>
            OpenMeter has no price for <span className="font-mono">{m.model}</span> under <span className="font-mono">{m.provider}</span>. Set one in the chart's{' '}
            <span className="font-mono">openmeter.prices</span>, in USD per token:
          </>
        )}
      </p>
      <CodeBlock className="mt-2" label={`Values to price ${m.model}`} code={noFeature ? featureValues(m) : priceValues(m)} />
      <p className="mt-2 text-xs text-muted-foreground">
        {noFeature
          ? 'With your own OpenMeter, create a feature with an LLM unit cost over this resource instead.'
          : 'With your own OpenMeter, create a price override for this provider and model instead.'}{' '}
        OpenMeter prices past usage at the price in effect now, so these requests are priced once it is set.
      </p>
    </li>
  )
}

/** The chart values that give a resource a priced feature. */
export function featureValues(m: PricingModel) {
  return `openmeter:
  modelResources:   # keep the resources you already list
    - name: ${m.resource}
      provider: <provider>   # e.g. openai, anthropic, bedrock`
}

/** The chart values that give a model a manual price. */
export function priceValues(m: PricingModel) {
  return `openmeter:
  prices:   # keep the prices you already list
    - provider: ${m.provider}
      model: ${m.model}
      pricing:
        input_per_token: "<USD>"
        output_per_token: "<USD>"`
}

const day = (ms: number) => new Date(ms).toLocaleDateString('en-US', { month: 'short', day: 'numeric', year: 'numeric' })
