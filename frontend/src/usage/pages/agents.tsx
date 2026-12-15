import { ChevronRight } from 'lucide-react'
import { useMemo } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { Money, TokenCount } from '@/usage/components/numbers'
import { EmptyState, PageHeader, Section } from '@/usage/components/page'
import { TrafficViews } from '@/usage/components/traffic-views'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { dataMode, type SpendRow, type SpendView, tagDimensionsOn } from '@/usage/data/catalog'
import { int } from '@/usage/lib/format'
import { groupName, tagLabel } from '@/usage/lib/tags'
import { cn } from '@/lib/utils'
import { rangeLabel, type TimeRange, useApp } from '@/usage/state/app-state'
import { useLive } from '@/usage/state/live'
import { costPerRequest, type Dim, mockSpendView, spendPath, trafficHref } from './spend-data'

// Traffic > Agents: calls and spend by agent tag, and, for one agent, by
// instance. Read from GET /spend grouped by agent and by instance, so the
// numbers are the Spend page's.

const api = dataMode === 'api'

function empty(range: TimeRange, by: Dim): SpendView {
  return {
    range,
    by,
    from: 0,
    to: 0,
    prevFrom: 0,
    rows: [],
    trend: { bucketMs: 86_400_000, points: [], order: [], labels: {} },
    period: { periodStart: 0, periodEnd: 0, monthToDateUsd: 0, trailingDailyUsd: 0, trailingDays: 0, remainingDays: 0, projectedUsd: 0 },
  }
}

/** One grouping's rows for the range, most spend first. */
function useRows(range: TimeRange, by: Dim, agent: string | null, enabled: boolean) {
  const filters = useMemo(() => (agent === null ? {} : { agent: [agent] }), [agent])
  const initial = useMemo(() => (api || !enabled ? empty(range, by) : mockSpendView(range, by, filters)), [range, by, filters, enabled])
  const { data, loaded } = useLive<SpendView>(api && enabled ? spendPath(range, by, filters) : null, initial, 60_000)
  const rows = useMemo(() => [...data.rows].sort((a, b) => b.spendUsd - a.spendUsd || b.requests - a.requests), [data.rows])
  return { rows, loaded }
}

export function AgentsPage() {
  const { range } = useApp()
  const [params, setParams] = useSearchParams()
  const tags = tagDimensionsOn()
  const agent = params.has('agent') ? (params.get('agent') ?? '') : null
  const agents = useRows(range, 'agent', null, tags)
  const instances = useRows(range, 'instance', agent, tags && agent !== null)

  const pick = (id: string | null) => {
    const next = new URLSearchParams(params)
    if (id === null) next.delete('agent')
    else next.set('agent', id)
    setParams(next, { replace: true })
  }

  return (
    <div className="flex flex-col">
      <PageHeader
        title="Agents"
        description={
          <>
            Calls and spend by agent, {rangeLabel(range)}. Pick an agent to see its instances. Only calls from a trusted client carry agent tags; the
            rest are untagged.
          </>
        }
      >
        <TrafficViews />
      </PageHeader>

      {!tags ? (
        <EmptyState title="Agent tags are off on this install. Turn on openmeter.meters.tagDimensions to group calls by agent." />
      ) : (
        <>
          <Section id="agents" title="Agents">
            <GroupTable dim="agent" rows={agents.rows} loaded={agents.loaded} selected={agent} onPick={(id) => pick(id === agent ? null : id)} />
          </Section>
          {agent !== null && (
            <Section
              id="instances"
              title={`Instances of ${tagLabel(agent)}`}
              description="Each instance is one run, conversation or job the agent tagged its calls with."
              actions={
                <Button variant="outline" size="sm" onClick={() => pick(null)}>
                  Close
                </Button>
              }
            >
              <GroupTable dim="instance" rows={instances.rows} loaded={instances.loaded} agent={agent} />
            </Section>
          )}
        </>
      )}
    </div>
  )
}

function GroupTable({
  dim,
  rows,
  loaded,
  selected,
  onPick,
  agent,
}: {
  dim: 'agent' | 'instance'
  rows: SpendRow[]
  loaded: boolean
  selected?: string | null
  onPick?: (id: string) => void
  agent?: string
}) {
  if (!loaded) return <Skeleton className="h-32 w-full" />
  if (rows.length === 0) return <EmptyState title={dim === 'agent' ? 'No calls in this range.' : 'No calls from this agent in this range.'} />
  const label = dim === 'agent' ? 'Agent' : 'Instance'
  return (
    <Table aria-label={dim === 'agent' ? 'Agents' : 'Instances'}>
      <TableHeader>
        <TableRow>
          <TableHead>{label}</TableHead>
          <TableHead className="text-right">Requests</TableHead>
          <TableHead className="text-right">Tokens</TableHead>
          <TableHead className="text-right">Spend</TableHead>
          <TableHead className="text-right">Per request</TableHead>
          <TableHead className="w-24" />
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((r) => {
          const href = trafficHref(dim, r, agent !== undefined ? { agent: [agent] } : {})
          const name = groupName(dim, r.id, r.label)
          return (
            <TableRow key={r.id} className={cn(selected === r.id && 'bg-muted')}>
              <TableCell className={cn(r.id === '' && 'text-muted-foreground')}>
                {onPick ? (
                  <button
                    type="button"
                    className="inline-flex items-center gap-1 font-medium underline-offset-2 hover:underline"
                    aria-expanded={selected === r.id}
                    onClick={() => onPick(r.id)}
                  >
                    {name}
                    <ChevronRight className={cn('size-3.5 transition-transform', selected === r.id && 'rotate-90')} aria-hidden="true" />
                  </button>
                ) : (
                  name
                )}
              </TableCell>
              <TableCell className="text-right tabular-nums">{int(r.requests)}</TableCell>
              <TableCell className="text-right">
                <TokenCount value={r.tokens} />
              </TableCell>
              <TableCell className="text-right">
                <Money value={r.unpriced && !r.spendUsd ? null : r.spendUsd} />
              </TableCell>
              <TableCell className="text-right">
                <Money value={costPerRequest(r)} precision="micro" />
              </TableCell>
              <TableCell className="text-right">
                {href && (
                  <Link className="text-sm underline-offset-2 hover:underline" to={href}>
                    Calls
                  </Link>
                )}
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}
