# Confirmed patterns

### Gateway kinds are handled as unstructured objects
The operator handles Gateway API and Envoy Gateway kinds as `unstructured.Unstructured`. It imports no typed Gateway API or Envoy Gateway module. See `operator/go.mod`, `reconcilers/routing.go`, `reconcilers/passthrough.go` and `unstructured_apply.go`.
**Confirmed:** 2026-11-20 (issue #233)

### Uncached unstructured reads need only the `get` verb
Unstructured reads go to the API server uncached, so reading a kind the operator does not watch needs only `get` RBAC, not `list` or `watch`. See `operator/internal/controller/passthroughmodel_endpoints.go:26-30` and `charts/nebari-llm-serving/templates/operator-clusterrole.yaml:72-77`. This holds as long as `operator/cmd/main.go` does not enable the `Unstructured` cache option on the manager's client.
**Confirmed:** 2026-11-20 (issue #233)

### Every dev tool pins `kubectl` to `--context kind-<CLUSTER_NAME>`
Dev scripts and make targets pass `--context kind-<CLUSTER_NAME>` to `kubectl` and never use the current context, so a developer's other clusters are not touched. See `dev/Makefile:28-32` and `dev/integration-up.sh:51-52`.
**Confirmed:** 2026-11-25 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### Dev make targets are the entry points for local cluster work
Each target in `dev/Makefile` has a `##` help comment, and local cluster work starts from a target rather than a raw script. See `dev/Makefile:37-177`.
**Confirmed:** 2026-11-25 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### Repo tooling written in Go lives under `operator/cmd/<tool>/`
It is run with `go run ./cmd/<tool>` from `operator/`. See `operator/cmd/check-default-images/main.go` and `.github/workflows/test.yaml:36-38`.
**Confirmed:** 2026-11-25 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### Docs pages embed `examples/*.yaml` through a `?raw` import
Pages import the file with `?raw` and show it with `ExampleCode.astro`, with no inline copy of the manifest. See `docs/test/docs-examples.test.mjs:36-48` and `docs/src/content/docs/architecture.mdx:5-6`.
**Confirmed:** 2026-11-25 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### Markdown transforms for the docs are remark plugins
They live in `docs/src/plugins/` and are unit-tested with vitest in `docs/tests/`. See `docs/astro.config.mjs:66`, `docs/src/plugins/remark-base-links.ts` and `docs/tests/remark-base-links.test.ts`.
**Confirmed:** 2026-11-25 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### A session probes a shared prerequisite once
When many tests depend on one prerequisite, the session checks it once and fails every dependent test with a single precise diagnosis instead of many unrelated errors. The model is NIC `journeys/conftest.py:58-87` (`gateway_reachable`).
**Confirmed:** 2026-11-25 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### A software pack is tested in CI by deploying NIC with `nebari-dev/deploy-nebari-action` and applying the pack's one Argo CD Application with its `add-software-pack` sub-action, `target-revision` set to the commit under test, so Argo CD pulls the chart from the pack's public GitHub repository
The action deploys NIC from a config file, waits for it to converge and destroys it when the job ends; the sub-action applies the pack's Application with a sync request and waits for the sync, for Healthy and for the pack's NebariApps. Argo CD fetches the commit by SHA, which also works for pull requests from forks, and needs the repository to be public. See `deploy-nebari-action` `README.md` ("Installing software packs") and `add-software-pack/action.yml` at v0.4.0, and nebari-dev/nebi-pack PR 64 (`.github/workflows/test.yaml`, `.github/ci/nebi-pack-application.yaml`). In this repo the revision reaches the Application through `dev/nic/render-pack-app.sh`, which writes the commit into `targetRevision`, and the journey workflow leaves the sub-action's `target-revision` empty (Q97), which has the same effect. Locally, `make -C dev nebari-up` and `make -C dev nebari-pack` follow the same steps (`dev/nic/wait-nic.sh` for the action's wait, `dev/nic/apply-pack-app.sh` for the sub-action's apply).
**Confirmed:** 2026-11-27 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### An operator setting is an environment variable read once in `LoadFromEnv` into `OperatorConfig`, set on the Deployment from a chart value, and passed to the reconcilers as `cfg`
Reconcilers never read the environment themselves. `operator/internal/config/config.go` reads each `LLM_*` variable once in `LoadFromEnv` into a field of `OperatorConfig`, `charts/nebari-llm-serving/templates/operator-deployment.yaml` sets the variable from a chart value (an optional one only when the value is non-empty), and the reconcilers get the struct as `cfg`. See `LLM_OIDC_JWKS_URL` (`config.go:45,150`, `operator-deployment.yaml:45-48`, `reconcilers/auth.go:254-256`).
**Confirmed:** 2026-12-02 (spec: docs/superpowers/specs/2026-11-24-ci-journey-tests-design.md)

### Chart defaults assume a Nebari install (NIC's Gateway, NIC's issuers); standalone installs override
Defaults name resources NIC creates, such as the Gateway and the `nebari-ca-issuer` ClusterIssuer, and a standalone install overrides them. See `charts/nebari-llm-serving/values.yaml:18-48` and the first entry of `docs/architecture/contracts.md`. The tracing example follows it by pointing at NIC's collector Service.
**Confirmed:** 2026-12-04 (issue #315)

### Docs pages embed files from `examples/` with `?raw` imports, and `docs/test/docs-examples.test.mjs` asserts on the examples and pages
A page imports the example with `?raw` and shows it with `ExampleCode.astro`, and the docs test parses the example and checks the page text against it. See `docs/src/content/docs/configuration.mdx:5-8`, `docs/src/content/docs/tracing.mdx:4-5` and `docs/test/docs-examples.test.mjs:193-197`.
**Confirmed:** 2026-12-04 (issue #315)
