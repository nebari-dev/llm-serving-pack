import { useSearchParams } from "react-router-dom";

import { CheckerHealth } from "@/components/CheckerHealth";
import { LimitsAdmin } from "@/components/LimitsAdmin";
import { LimitsPeople } from "@/components/LimitsPeople";
import { Tabs, TabsIndicator, TabsList, TabsPanel, TabsTab } from "@/components/ui/tabs";

const tabs = ["limits", "people", "checkers"] as const;
type Tab = (typeof tabs)[number];

/**
 * Admin > Limits: the limits themselves, who is near theirs, and whether the
 * limit checkers are working. The tab is in the URL (?tab=), so a link opens it.
 */
export function LimitsPage() {
  const [params, setParams] = useSearchParams();
  const asked = params.get("tab");
  const tab: Tab = tabs.includes(asked as Tab) ? (asked as Tab) : "limits";

  return (
    <div className="flex w-full flex-col gap-6 px-10 py-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl tracking-tight">Limits</h1>
        <p className="text-muted-foreground text-sm">
          How much each person may spend in a month: a default for everyone, and limits for a group
          or one person that replace it.
        </p>
      </header>

      <Tabs
        value={tab}
        onValueChange={(v) =>
          setParams(v === "limits" ? {} : { tab: String(v) }, { replace: true })
        }
      >
        <TabsList aria-label="Limits views">
          <TabsTab value="limits">Limits</TabsTab>
          <TabsTab value="people">People</TabsTab>
          <TabsTab value="checkers">Checker health</TabsTab>
          <TabsIndicator />
        </TabsList>
        <TabsPanel value="limits" className="pt-6">
          <LimitsAdmin />
        </TabsPanel>
        <TabsPanel value="people" className="pt-6">
          <LimitsPeople />
        </TabsPanel>
        <TabsPanel value="checkers" className="pt-6">
          <CheckerHealth />
        </TabsPanel>
      </Tabs>
    </div>
  );
}
