---
title: Key-manager UI development
---
A one-command local environment for working on the pack's web app, with a
populated model list and hot reload. The app holds the Models pages, Keys,
Usage, the admin pages (Model health, All API keys, Limits) and the usage
pages under `src/usage/`. You do not need to understand the operator,
the gateway, or Kubernetes to use it.

## What you get

The UI is a React 19 + TypeScript app (Vite, Tailwind, shadcn/ui) that lives in
`frontend/` at the repo root. It is a standalone single-page app: in production
it is built to a static bundle and served by its own nginx container image, and
it talks to the key-manager only over `/api/*`.

`make run-dev` (or `cd dev && ./run-dev.sh`) brings up a local
[kind](https://kind.sigs.k8s.io/) cluster with the operator, the key-manager (in
dev mode, so no Keycloak login), and three OpenRouter passthrough models, then:

- port-forwards the key-manager API to `http://localhost:8080`, and
- starts the Vite dev server at `http://localhost:5173` with hot module reload,
  proxying `/api/*` to the port-forwarded key-manager.

You develop against `http://localhost:5173`.

## Prerequisites

- Docker, [kind](https://kind.sigs.k8s.io/docs/user/quick-start/#installation), kubectl, helm, and Go 1.26.10+.
- [Node.js](https://nodejs.org) 22+ and npm (for the Vite dev server).
- An [OpenRouter API key](https://openrouter.ai/keys).

## Setup

```bash
cd dev
cp .env.example .env
# edit .env and set OPENROUTER_API_KEY=sk-or-v1-...
./run-dev.sh          # or: make run-dev  (from dev/)  ·  make ui  (from repo root)
```

First run creates the cluster and builds images, so it takes a few minutes.
Later runs reuse the cluster and start in seconds. When it is ready you will see:

```
key-manager API:   http://localhost:8080
Vite dev server:   http://localhost:5173   <-- develop here
```

Open `http://localhost:5173`. The dev server runs with `VITE_DEV_NO_AUTH=true`,
so the Keycloak PKCE login is bypassed and you are signed in automatically as
user `dev` (group `llm`). The model list shows `claude-sonnet-45`,
`gemini-25-flash`, and `llama-33-70b`. Mint and revoke keys against them as a
real user would.

Press Ctrl-C to stop; the port-forward is cleaned up for you. The cluster keeps
running for the next `make run-dev`.

## Editing the UI

The React source lives under `frontend/src/`. Edit any file there and the Vite
dev server at `:5173` hot-reloads the browser. The dev server proxies `/api/*`
to the port-forwarded key-manager, so the UI talks to a real backend (real
models, real key minting) while you iterate on components, styles, and state.

### Auth in dev mode

In production the SPA owns login: `keycloak-js` performs a `login-required` PKCE
redirect to Keycloak, obtains an access token, and the app sends
`Authorization: Bearer <token>` on every `/api` call. The dev loop shortcuts
this on both ends:

- The Vite dev server sets `VITE_DEV_NO_AUTH=true`, which skips the keycloak-js
  redirect so you never hit a login screen.
- The in-cluster key-manager runs with `LLM_DEV_MODE=true`, which bypasses auth
  and injects a fixed identity (`dev`, group `llm`). So `/api/me` returns that
  identity and every `/api/*` call works without a token.

Never enable dev mode in a real deployment.

## Frontend quality gate

Before opening a PR, run the same checks CI runs, from `frontend/`:

```bash
cd frontend
npm run build   # tsc -b && vite build
npm test        # vitest
npm run check   # biome lint + format
npm run e2e     # Playwright, in a real browser
```

### Run the end-to-end tests

The specs in `frontend/e2e/` drive the built app in Chromium. They need no
cluster and no Keycloak: sign-in and every `/api` call are stubbed in
`e2e/fixtures.ts`. Install the browser once, then run them:

```bash
cd frontend
npx playwright install chromium
npm run e2e       # headless
npm run e2e:ui    # Playwright's UI, to step through a test
```

`npm run e2e` builds the app into `dist-e2e/` with `--mode e2e`, because a
production build ignores the sign-in stub. Never deploy that directory.

`e2e/a11y.spec.ts` scans the Models and Keys pages and each menu and dialog on
them with [axe](https://github.com/dequelabs/axe-core), in the light and dark
themes, and fails on any WCAG 2.1 A or AA violation it finds. Fix a violation
rather than excluding it. One that can't be fixed here goes in that file's
`EXCLUDED` list, with the reason and a date to review it.

To test against a real key manager, start the local stack with `make run-dev`
(it sets `VITE_DEV_NO_AUTH=true`), then point Playwright at it:

```bash
E2E_BASE_URL=http://localhost:5173 npm run e2e
```

That runs only `e2e/live.spec.ts`, with nothing stubbed. It creates a key for
the first model in the list and revokes it.

## Shipping a change

The UI ships as its own image
(`ghcr.io/nebari-dev/llm-serving-pack/frontend`, nginx serving the built
bundle) - it is no longer embedded in the Go key-manager binary. Committing your
edits to `frontend/` is all that is needed for them to ship: CI builds and
publishes the frontend image on merge, and a chart upgrade rolls it out.

During local development you iterate against the Vite dev server (`make ui` in
`dev/`), which hot-reloads on save and proxies `/api` to the port-forwarded
key-manager - there is no in-cluster frontend pod in the dev stack to rebuild or
restart. (`make build-images` builds only the operator, key-manager, and
mock-vllm images.)

## API reference (what the UI calls)

All under `/api`, all gated by auth (bypassed in dev mode). Each route's full
contract is in `docs/architecture/contracts.md`.

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/me` | Current user identity (username, groups). |
| GET | `/api/models` | Models the user may mint keys for, each with its access, the model IDs it serves and its readiness (`Phase`, `ReadyReplicas`, `DesiredReplicas`). |
| GET | `/api/keys` | The user's existing keys. |
| POST | `/api/keys` | Mint a key. Body: `{"modelName": "<model>"}`, with an optional `description` and `expiresAt`. |
| PATCH | `/api/keys/{namespace}/{model}/{clientID}` | Rename a key. |
| DELETE | `/api/keys/{namespace}/{model}/{clientID}` | Revoke a key. |
| GET | `/api/usage/me` | The user's spend this month and per key (`usage.enabled`, with `limits.enabled` or tag dimensions). |
| GET | `/api/limits/me` | The user's spend limit (`limits.enabled`). |
| GET | `/api/admin/models`, `/api/admin/keys` | Model health and every key (`keyManager.adminGroups`). |
| DELETE | `/api/admin/keys/{namespace}/{model}/{clientID}` | Revoke anyone's key (`keyManager.adminGroups`). |
| GET, PUT, DELETE | `/api/limits`, `/api/limits/default`, `/api/limits/groups`, `/api/limits/people` | Read and set limits (limits admins). |
| GET | `/api/limits/spend`, `/api/limits/spend/{subject}`, `/api/limits/checkers` | People near their limit, one person, checker health (limits admins). |
| GET | `/api/v1/...` | The usage pages' data, passed on to the usage API (`openmeter.enabled`). |

## Troubleshooting

- **`SSL_ERROR_RX_RECORD_TOO_LONG` / "Secure Connection Failed"** - the dev
  server is plain HTTP. Use `http://localhost:5173` (or `:8080`), not `https://`.
  If your browser force-upgrades localhost to HTTPS, use a private window or
  disable HTTPS-Only mode for the site.
- **Model list is empty** - the key-manager resyncs models every 30s; give it a
  moment after `make run-dev`, or check `kubectl -n llm-operator-system get passthroughmodel`.
- **`make run-dev` says `OPENROUTER_API_KEY is not set`** - create `dev/.env`
  from `dev/.env.example` and set the key.
- **Start over** - `make teardown` deletes the cluster; `make run-dev` rebuilds it.

## Related

- [Local Development](/local-development/) - the full local dev path (operator,
  passthrough models, inference).
- [Installation](/installation/) - real-cluster deployment with
  Keycloak and the gateway.
