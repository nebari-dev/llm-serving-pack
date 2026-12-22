import { lazy, Suspense, useState } from "react";
import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";

import { AppShell } from "@/components/AppShell";
import { Spinner } from "@/components/ui/spinner";
import { useAccess } from "@/hooks/useAccess";
import { AdminKeysPage } from "@/pages/AdminKeysPage";
import { AdminModelDetailPage } from "@/pages/AdminModelDetailPage";
import { AdminModelsPage } from "@/pages/AdminModelsPage";
import { KeysPage } from "@/pages/KeysPage";
import { LimitsPage } from "@/pages/LimitsPage";
import { LimitsPersonPage } from "@/pages/LimitsPersonPage";
import { ModelDetailPage } from "@/pages/ModelDetailPage";
import { ModelsPage } from "@/pages/ModelsPage";
import { MyUsagePage } from "@/pages/MyUsagePage";
import { UsageBoundary } from "@/pages/UsageUnavailable";

// The usage pages load on first visit, after their catalog: some of their
// modules derive data from it as they are imported. Nothing outside src/usage
// imports from it except here, so an install without the usage API never
// loads the pages or calls that API.
//
// React keeps a lazy component's failed load for good, so a failure puts a
// new one in place for the next visit or "Try again".
let currentUsageArea = lazyUsageArea();

function lazyUsageArea() {
  return lazy(async () => {
    try {
      const { hydrate } = await import("@/usage/data/catalog");
      await hydrate();
      return await import("@/usage/UsageArea");
    } catch (e) {
      currentUsageArea = lazyUsageArea();
      throw e;
    }
  });
}

function UsageRoute() {
  const [UsageArea, setUsageArea] = useState(() => currentUsageArea);
  return (
    <UsageBoundary onRetry={() => setUsageArea(() => currentUsageArea)}>
      <Suspense fallback={<PageLoading />}>
        <UsageArea />
      </Suspense>
    </UsageBoundary>
  );
}

export default function App() {
  return (
    <BrowserRouter>
      <AppRoutes />
    </BrowserRouter>
  );
}

/** The routes, apart from the router, so a test can render them at a path. */
export function AppRoutes() {
  const access = useAccess();

  return (
    <Routes>
      <Route element={<AppShell />}>
        <Route index element={<ModelsPage />} />
        <Route path="models/:namespace/:name" element={<ModelDetailPage />} />
        <Route path="keys" element={<KeysPage />} />
        {access.myUsage && <Route path="my-usage" element={<MyUsagePage />} />}
        {access.modelsAdmin && <Route path="admin/models" element={<AdminModelsPage />} />}
        {access.modelsAdmin && <Route path="admin/keys" element={<AdminKeysPage />} />}
        {access.modelsAdmin && (
          <Route path="admin/models/:kind/:namespace/:name" element={<AdminModelDetailPage />} />
        )}
        {access.limitsAdmin && <Route path="admin/limits" element={<LimitsPage />} />}
        {access.limitsAdmin && (
          <Route path="admin/limits/people/:subject" element={<LimitsPersonPage />} />
        )}
        {access.usage && <Route path="usage/*" element={<UsageRoute />} />}
        {/* Any other path, such as a page this person is not offered, goes home:
            once their groups are known, so a reload of an admin page stays on it. */}
        <Route path="*" element={access.ready ? <Navigate to="/" replace /> : <PageLoading />} />
      </Route>
    </Routes>
  );
}

function PageLoading() {
  return (
    <div className="flex flex-1 items-center justify-center py-16">
      <Spinner />
    </div>
  );
}
