import { defineConfig, devices } from "@playwright/test";

const PORT = 4173;

// Set to run the live spec against an app that is already up with a real key
// manager behind it, such as `make run-dev`'s http://localhost:5173.
const liveURL = process.env.E2E_BASE_URL;

export default defineConfig({
  testDir: "./e2e",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 2 : 0,
  reporter: process.env.CI ? [["github"], ["html", { open: "never" }]] : "list",

  use: {
    baseURL: liveURL ?? `http://localhost:${PORT}`,
    trace: "on-first-retry",
  },

  projects: [
    liveURL
      ? { name: "live", testMatch: "live.spec.ts", use: devices["Desktop Chrome"] }
      : { name: "chromium", testIgnore: "live.spec.ts", use: devices["Desktop Chrome"] },
  ],

  // A production-mode build ignores window.__PW_E2E_AUTH__, so the tests build
  // in their own mode. That build can skip sign-in, so it goes to its own
  // directory and never to dist/, which is what ships.
  webServer: liveURL
    ? undefined
    : {
        command: `npm run build -- --mode e2e --outDir dist-e2e && npm run preview -- --outDir dist-e2e --port ${PORT} --strictPort`,
        url: `http://localhost:${PORT}`,
        timeout: 120_000,
        // Never reuse a server: it could be serving an old build.
        reuseExistingServer: false,
      },
});
