import {
  ArrowLeftRight,
  Boxes,
  ChartNoAxesColumn,
  CircleDollarSign,
  Gauge,
  HeartPulse,
  KeyRound,
  KeySquare,
  type LucideIcon,
  SlidersHorizontal,
  Tags,
  Wallet,
} from "lucide-react";
import { NavLink, useLocation } from "react-router-dom";

import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuLabel,
  SidebarTrigger,
} from "@/components/ui/sidebar";
import { useAccess } from "@/hooks/useAccess";

type Item = { to: string; label: string; icon: LucideIcon };
type Group = { label?: string; items: Item[] };

/**
 * The left nav. Everyone gets their own pages; the Admin group holds the pages
 * about everyone (model health, usage and limits) and lists only those this person is
 * offered, so it is absent for someone offered none.
 */
export function AppSidebar() {
  const { pathname } = useLocation();
  const access = useAccess();

  const admin: Item[] = [];
  if (access.usage) {
    admin.push(
      { to: "/usage", label: "Overview", icon: Gauge },
      { to: "/usage/traffic", label: "Traffic", icon: ArrowLeftRight },
      { to: "/usage/spend", label: "Spend", icon: CircleDollarSign },
      { to: "/usage/keys", label: "Key usage", icon: ChartNoAxesColumn },
      { to: "/usage/pricing", label: "Pricing", icon: Tags },
    );
  }
  if (access.limitsAdmin) {
    admin.push({ to: "/admin/limits", label: "Limits", icon: SlidersHorizontal });
  }
  if (access.modelsAdmin) {
    admin.push(
      { to: "/admin/models", label: "Model health", icon: HeartPulse },
      { to: "/admin/keys", label: "All API keys", icon: KeySquare },
    );
  }

  const mine: Item[] = [
    { to: "/", label: "Models", icon: Boxes },
    { to: "/keys", label: "Keys", icon: KeyRound },
  ];
  if (access.myUsage) {
    mine.push({ to: "/my-usage", label: "Usage", icon: Wallet });
  }

  const groups: Group[] = [{ items: mine }];
  if (admin.length > 0) {
    groups.push({ label: "Admin", items: admin });
  }

  // "/" and "/usage" are also prefixes of other pages, so they match exactly.
  // Model detail pages belong to Models.
  const isActive = (to: string) =>
    to === "/"
      ? pathname === "/" || pathname.startsWith("/models/")
      : to === "/usage"
        ? pathname === to
        : pathname.startsWith(to);

  return (
    <Sidebar
      className="relative h-full rounded-none border-sidebar-border border-r"
      aria-label="Primary"
    >
      <SidebarContent>
        <div className="flex flex-col gap-4">
          {groups.map((g) => (
            <SidebarGroup
              key={g.label ?? "main"}
              role="group"
              aria-labelledby={g.label ? `nav-${g.label}` : undefined}
              aria-label={g.label ? undefined : "Your pages"}
            >
              {g.label ? (
                // Sentence case, no all-caps: override nebari's uppercase label.
                <SidebarGroupLabel
                  id={`nav-${g.label}`}
                  className="text-xs normal-case tracking-normal"
                >
                  {g.label}
                </SidebarGroupLabel>
              ) : null}
              <SidebarMenu>
                {g.items.map(({ to, label, icon: Icon }) => (
                  <SidebarMenuItem key={to}>
                    <SidebarMenuButton
                      active={isActive(to)}
                      tooltip={label}
                      render={<NavLink to={to} end />}
                    >
                      <Icon className="size-4 shrink-0" aria-hidden="true" />
                      <SidebarMenuLabel>{label}</SidebarMenuLabel>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroup>
          ))}
        </div>
      </SidebarContent>
      {/* The collapse button sits at the foot of the nav, at the right edge
          when open and centered over the icons when collapsed. */}
      <SidebarFooter className="flex justify-end border-sidebar-border border-t bg-transparent group-data-[state=collapsed]/sidebar:justify-center">
        <SidebarTrigger className="hover:bg-sidebar-accent" />
      </SidebarFooter>
    </Sidebar>
  );
}
