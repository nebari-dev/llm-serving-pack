import { X } from 'lucide-react'
import { useState } from 'react'
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuItem, DropdownMenuPortal, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { knownAgents, surfaces, type TagDim, tagDimLabels, tagLabel, type TagFilters } from '@/usage/lib/tags'
import { cn } from '@/lib/utils'

// Filter controls for surface, agent, instance and user. Spend and Traffic
// both mount them; the caller owns the values (the URL) and the change handler.

/** Surface is a short fixed list, so it is a menu; the others are open-ended, so they take typed values. */
export function TagFilterControls({ values, onChange, only }: { values: TagFilters; onChange: (dim: TagDim, v: string[]) => void; only?: TagDim[] }) {
  const show = (d: TagDim) => !only || only.includes(d)
  return (
    <>
      {show('surface') && <SurfaceMenu selected={values.surface} onChange={(v) => onChange('surface', v)} />}
      {show('agent') && <TextFilter dim="agent" selected={values.agent} onChange={(v) => onChange('agent', v)} suggestions={knownAgents} />}
      {show('instance') && <TextFilter dim="instance" selected={values.instance} onChange={(v) => onChange('instance', v)} />}
      {show('user') && <TextFilter dim="user" selected={values.user} onChange={(v) => onChange('user', v)} />}
    </>
  )
}

function SurfaceMenu({ selected, onChange }: { selected: string[]; onChange: (v: string[]) => void }) {
  const active = selected.length > 0
  // A surface from a shared link that isn't in the list still shows, so it can be unticked.
  const options = [...surfaces, ...selected.filter((s) => s !== '' && !surfaces.includes(s)), '']
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger variant={active ? 'outline' : 'ghost'} className={cn('h-7 gap-1 px-2 text-xs', active && 'border-border-strong bg-card')} showExpandIcon>
        {tagDimLabels.surface}
        {active && <span className="max-w-40 truncate font-mono text-foreground">: {selected.length === 1 ? tagLabel(selected[0]) : `${selected.length} selected`}</span>}
      </DropdownMenuTrigger>
      <DropdownMenuPortal>
        <DropdownMenuContent className="w-56">
          {options.map((v) => (
            <DropdownMenuCheckboxItem
              key={v}
              checked={selected.includes(v)}
              closeOnClick={false}
              onCheckedChange={(checked) => onChange(checked ? [...selected, v] : selected.filter((s) => s !== v))}
            >
              <span className="font-mono text-xs">{tagLabel(v)}</span>
            </DropdownMenuCheckboxItem>
          ))}
          {active && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem onClick={() => onChange([])}>Clear surface</DropdownMenuItem>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenuPortal>
    </DropdownMenu>
  )
}

/** Chips for the chosen values, and a box that adds one on Enter. */
function TextFilter({ dim, selected, onChange, suggestions }: { dim: TagDim; selected: string[]; onChange: (v: string[]) => void; suggestions?: string[] }) {
  const [draft, setDraft] = useState('')
  const label = tagDimLabels[dim]
  const add = () => {
    const v = draft.trim()
    setDraft('')
    if (v && !selected.includes(v)) onChange([...selected, v])
  }
  return (
    <span className="inline-flex items-center gap-1" role="group" aria-label={`${label} filter`}>
      {selected.map((v) => (
        <span key={v} className="inline-flex h-7 items-center gap-1 rounded-md border border-border-strong bg-card px-2 text-xs">
          {label}: <span className={cn('font-mono', v === '' && 'italic')}>{tagLabel(v)}</span>
          <button type="button" aria-label={`Remove ${label.toLowerCase()} ${tagLabel(v)}`} onClick={() => onChange(selected.filter((s) => s !== v))} className="rounded-sm hover:bg-muted">
            <X className="size-3" />
          </button>
        </span>
      ))}
      <input
        type="text"
        value={draft}
        list={suggestions ? `tag-${dim}-suggestions` : undefined}
        placeholder={dim === 'user' ? 'Username…' : `${label}…`}
        aria-label={`Add ${label.toLowerCase()} filter`}
        title={dim === 'user' ? 'Type a username and press Enter' : `Type a ${dim} and press Enter`}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault()
            add()
          }
        }}
        onBlur={add}
        className="h-7 w-28 rounded-md border border-border bg-transparent px-2 text-xs placeholder:text-muted-foreground focus-visible:border-border-strong focus-visible:outline-none"
      />
      {suggestions && (
        <datalist id={`tag-${dim}-suggestions`}>
          {suggestions.map((s) => (
            <option key={s} value={s} />
          ))}
        </datalist>
      )}
    </span>
  )
}
