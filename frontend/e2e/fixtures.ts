import { test as base, type Page, type Route } from "@playwright/test";

import type { ApiKey, CreateKeyInput, RawModelInfo } from "../src/lib/types";

/** The secret the stubbed POST /api/keys returns. */
export const NEW_SECRET = "sk-e2e-only-shown-once";

const user = { username: "jane", name: "Jane Doe", email: "jane@example.com" };

export const llama: RawModelInfo = {
  Name: "llama",
  Namespace: "models",
  ModelName: "llama",
  Public: true,
  Groups: null,
  Passthrough: false,
  Provider: "",
  Models: ["meta/llama-3"],
  Phase: "Ready",
  ReadyReplicas: 1,
  DesiredReplicas: 1,
};

export const notebookKey: ApiKey = {
  clientId: "user-jane-1",
  creator: "jane",
  description: "Research notebook",
  createdAt: "2026-01-02T12:00:00Z",
  modelName: "llama",
  namespace: "models",
};

/**
 * The key manager as the app sees it, held in memory: a created key shows up
 * in the next list and a revoked one is gone. Change `models` or `keys` before
 * the page loads, and use `failWith` to make a route fail.
 */
export class FakeKeyManager {
  models: RawModelInfo[] = [llama];
  keys: ApiKey[] = [notebookKey];
  /** Requests no handler here answers. A test that makes one fails. */
  readonly unexpected: string[] = [];
  private readonly failures = new Map<string, { status: number; body: string }>();

  /** Makes every `method` request under `path` fail. */
  failWith(method: string, path: string, status: number, body: string) {
    this.failures.set(`${method} ${path}`, { status, body });
  }

  async handle(route: Route) {
    const request = route.request();
    const method = request.method();
    const { pathname } = new URL(request.url());

    for (const [key, { status, body }] of this.failures) {
      const [failMethod, failPath] = key.split(" ");
      if (method === failMethod && pathname.startsWith(failPath)) {
        return route.fulfill({ status, body, contentType: "text/plain" });
      }
    }

    if (method === "GET" && pathname === "/api/me") {
      return route.fulfill({ json: { ...user, groups: ["llm"], admin: false } });
    }
    if (method === "GET" && pathname === "/api/models") {
      return route.fulfill({ json: { models: this.models } });
    }
    if (method === "GET" && pathname === "/api/keys") {
      return route.fulfill({ json: { keys: this.keys, lastUsed: null } });
    }
    if (method === "POST" && pathname === "/api/keys") {
      const input = request.postDataJSON() as CreateKeyInput;
      const clientId = `user-jane-${this.keys.length + 1}`;
      this.keys = [...this.keys, { ...notebookKey, ...input, clientId }];
      return route.fulfill({ status: 201, json: { clientId, apiKey: NEW_SECRET } });
    }
    const key = this.keys.find(
      (k) => pathname === `/api/keys/${k.namespace}/${k.modelName}/${k.clientId}`,
    );
    if (method === "DELETE" && key) {
      this.keys = this.keys.filter((k) => k !== key);
      return route.fulfill({ status: 204 });
    }

    this.unexpected.push(`${method} ${pathname}`);
    return route.fulfill({ status: 501, body: "not stubbed" });
  }
}

/** Signs the page in without Keycloak, through the hook in src/auth/keycloak.ts. */
async function signIn(page: Page) {
  await page.addInitScript(
    (idTokenParsed) => {
      Object.assign(window, {
        __PW_E2E_AUTH__: { authenticated: true, token: "e2e-token", idTokenParsed },
      });
    },
    { name: user.name, preferred_username: user.username, email: user.email },
  );
}

export const test = base.extend<{ keyManager: FakeKeyManager }>({
  // `auto`: every test is signed in and stubbed, whether or not it names this.
  keyManager: [
    async ({ page }, use) => {
      const keyManager = new FakeKeyManager();
      await signIn(page);
      await page.route(
        (url) => url.pathname.startsWith("/api/"),
        (route) => keyManager.handle(route),
      );
      // The checked-in public/config.json is a local-dev file people edit, so
      // the tests bring their own: no limits, no usage pages.
      await page.route("**/config.json", (route) =>
        route.fulfill({
          json: { keycloak: { url: "http://keycloak.invalid", realm: "e2e", clientId: "e2e" } },
        }),
      );

      await use(keyManager);

      expect(keyManager.unexpected, "requests with no stub").toEqual([]);
    },
    { auto: true },
  ],
});

export const expect = test.expect;
