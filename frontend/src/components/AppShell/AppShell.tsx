import { Outlet } from "react-router-dom";

import { Topbar } from "@/components/Topbar";
import { SidebarProvider } from "@/components/ui/sidebar";
import { useSidebarCollapsed } from "@/hooks/useSidebarCollapsed";

import { AppSidebar } from "./AppSidebar";

/** The frame every page shares: the top bar, the left nav and the page. */
export function AppShell() {
  const [collapsed, setCollapsed] = useSidebarCollapsed();

  return (
    <SidebarProvider collapsed={collapsed} onCollapsedChange={setCollapsed}>
      <div className="flex h-dvh flex-col overflow-hidden bg-canvas text-foreground">
        <Topbar />
        <div className="flex min-h-0 flex-1">
          <AppSidebar />
          <main className="relative flex min-w-0 flex-1 flex-col overflow-y-auto" id="main">
            <Outlet />
          </main>
        </div>
      </div>
    </SidebarProvider>
  );
}
