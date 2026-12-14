import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import { applyAppConfig, loadAppConfig } from "@/app/config";
import { THEME_STORAGE_KEY } from "@/app/theme";
import { ThemeProvider } from "@/hooks/theme-provider";
import { queryClient } from "@/lib/queryClient";

import App from "./App.tsx";

import "./index.css";

const rootElement = document.getElementById("root");
if (!rootElement) {
  throw new Error("Root element not found");
}

// The gateway signed the person in before this page loaded, so there is no
// login step here. Apply branding from /config.json (frontend.branding.* in
// the chart) before the first paint: page title, favicon, and theme token
// overrides. Tolerant of a missing config so a branding-less setup still
// boots; no-op when no branding is configured, so existing deployments look
// unchanged.
try {
  applyAppConfig(await loadAppConfig());
} catch {
  // Branding is best-effort; fall back to the built-in defaults.
}

createRoot(rootElement).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <ThemeProvider storageKey={THEME_STORAGE_KEY}>
        <App />
      </ThemeProvider>
    </QueryClientProvider>
  </StrictMode>,
);
