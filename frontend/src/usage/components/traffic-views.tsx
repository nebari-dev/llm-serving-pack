import { NavLink } from 'react-router-dom'
import { tagDimensionsOn } from '@/usage/data/catalog'
import { cn } from '@/lib/utils'

/**
 * Traffic's two views: every request, and calls by agent. The agent view
 * needs the meters' tag dimensions, so without them there is nothing to switch.
 */
export function TrafficViews() {
  if (!tagDimensionsOn()) return null
  const item = ({ isActive }: { isActive: boolean }) =>
    cn(
      'rounded-md px-2.5 py-1 text-sm transition-colors hover:text-foreground',
      isActive ? 'bg-muted font-medium text-foreground' : 'text-muted-foreground',
    )
  return (
    <nav aria-label="Traffic views" className="flex items-center gap-1">
      <NavLink to="/usage/traffic" end className={item}>
        Requests
      </NavLink>
      <NavLink to="/usage/traffic/agents" className={item}>
        Agents
      </NavLink>
    </nav>
  )
}
