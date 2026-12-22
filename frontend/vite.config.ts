/// <reference types="vitest/config" />

import path from "node:path";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, loadEnv } from "vite";

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd(), "");
  // In local dev Vite stands in for the production nginx layer and proxies the
  // backend routes to the key-manager API. Override with WEBAPI_URL to point at
  // an in-cluster ClusterIP instead of a locally running key-manager.
  const apiTarget = env.WEBAPI_URL ?? "http://localhost:8080";

  return {
    // The Tailwind plugin is required for Tailwind v4 utilities and shadcn
    // component styles to compile in dev and build.
    plugins: [react(), tailwindcss()],

    resolve: {
      alias: {
        // shadcn emits imports like "@/components" and "@/lib/utils".
        "@": path.resolve(__dirname, "./src"),
      },
    },

    server: {
      proxy: {
        // The usage pages' API. In a cluster the key-manager passes /api/v1/
        // on to it; set USAGE_API_URL to reach a usage API directly instead,
        // such as a locally running openmeter-api (usage-console/server).
        ...(env.USAGE_API_URL
          ? { "/api/v1": { target: env.USAGE_API_URL, changeOrigin: true } }
          : {}),
        "/api": { target: apiTarget, changeOrigin: true },
      },
    },

    test: {
      environment: "jsdom",
      globals: true,
      setupFiles: "./src/test/setup.ts",
      css: true,
      include: ["src/**/*.{test,spec}.{ts,tsx}"],
      // The usage pages' tests run on their seeded fixtures, not the usage API.
      // A zone west of UTC, so a test that needs a UTC date fails when the code
      // formats it in local time; CI's own zone is UTC, which would hide that.
      env: { VITE_DATA: "mock", TZ: "America/Los_Angeles" },
    },
  };
});
