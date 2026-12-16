import { Check, ChevronDown, Clock, Search } from 'lucide-react'
import { Navigate, Route, Routes } from 'react-router-dom'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuGroupLabel,
  DropdownMenuItem,
  DropdownMenuPortal,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Toaster } from '@/components/ui/toast'
import { CommandPalette } from '@/usage/components/command-palette'
import { Kbd } from '@/usage/components/page'
import { ReceiptDrawer } from '@/usage/components/receipt-drawer'
import { AgentsPage } from '@/usage/pages/agents'
import { KeysPage } from '@/usage/pages/keys'
import { OverviewPage } from '@/usage/pages/overview'
import { PricingPage } from '@/usage/pages/pricing'
import { SpendPage } from '@/usage/pages/spend'
import { TrafficPage } from '@/usage/pages/traffic'
import { AppStateProvider, timeRanges, useApp } from '@/usage/state/app-state'

/**
 * The usage pages (everyone's usage, from the usage API), mounted under
 * /usage. App.tsx loads this only after the catalog (data/catalog hydrate()).
 */
export default function UsageArea() {
  return (
    <AppStateProvider>
      <UsageFrame />
    </AppStateProvider>
  )
}

function UsageFrame() {
  const { density } = useApp()
  return (
    <div className="flex min-h-full flex-col" data-density={density}>
      <UsageToolbar />
      <Routes>
        <Route index element={<OverviewPage />} />
        <Route path="traffic" element={<TrafficPage />} />
        <Route path="traffic/agents" element={<AgentsPage />} />
        <Route path="spend" element={<SpendPage />} />
        <Route path="keys" element={<KeysPage />} />
        <Route path="pricing" element={<PricingPage />} />
        <Route path="*" element={<Navigate to="/usage" replace />} />
      </Routes>
      <ReceiptDrawer />
      <CommandPalette />
      <Toaster />
    </div>
  )
}

/** The controls every usage page shares: jump to a key, model or trace, and the one time range. */
function UsageToolbar() {
  const { range, setRange, setPaletteOpen } = useApp()
  return (
    <div className="flex flex-wrap items-center justify-end gap-2 border-b border-border px-6 py-2">
      <Button
        variant="outline"
        className="hidden w-72 justify-between bg-canvas text-muted-foreground hover:no-underline md:inline-flex"
        onClick={() => setPaletteOpen(true)}
      >
        <span className="inline-flex items-center gap-2">
          <Search className="size-4" />
          Jump to key, model, trace ID
        </span>
        <Kbd>⌘K</Kbd>
      </Button>

      <DropdownMenu modal={false}>
        <DropdownMenuTrigger variant="ghost" className="gap-1.5" aria-label="Time range">
          <Clock className="size-4" />
          <span className="text-sm">{timeRanges.find((t) => t.value === range)?.label}</span>
          <ChevronDown className="size-4" />
        </DropdownMenuTrigger>
        <DropdownMenuPortal>
          <DropdownMenuContent align="end" className="w-56">
            <DropdownMenuGroup>
              <DropdownMenuGroupLabel className="text-xs tracking-normal normal-case">Shared by Overview, Traffic and Spend</DropdownMenuGroupLabel>
              {timeRanges.map((t) => (
                <DropdownMenuItem key={t.value} onClick={() => setRange(t.value)} className="justify-between">
                  {t.label}
                  {range === t.value && <Check className="size-4" />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenuPortal>
      </DropdownMenu>
    </div>
  )
}
