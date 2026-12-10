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

### Every action is pinned by full commit SHA with a trailing `# vX.Y.Z` comment
A workflow `uses:` line names the action's full commit SHA, followed by a comment with the release it is, so the code that runs cannot move under a tag. See `.github/workflows/lint.yaml:14-22`, `test.yaml:15,31`, `chart-render.yaml:26-31` and `release.yaml:19`.
**Confirmed:** 2026-12-04 (spec: docs/superpowers/specs/2026-12-03-ci-journeys-phase2-design.md)

### A job's `name:` is the status-check context the ruleset requires, and jobs run on `ubuntu-latest`
The `name:` of a job is the context that the ruleset requires, so renaming a job changes what a PR must pass. Jobs run on `ubuntu-latest`. See `.github/workflows/lint.yaml:10-12`, `test.yaml:10-12` and ruleset 17703874 (`required_status_checks`).
**Confirmed:** 2026-12-04 (spec: docs/superpowers/specs/2026-12-03-ci-journeys-phase2-design.md)

### A CI check with logic of its own is a script under `scripts/`, called by a workflow step and usable locally through a root `Makefile` target
The workflow step only calls the script, so the same check runs on a developer's machine. See `scripts/check-examples-render.sh` (`lint.yaml:96-97`, `Makefile:37-38`) and `scripts/diff-default-render.sh` (`chart-render.yaml:33-39`, `Makefile:40-41`).
**Confirmed:** 2026-12-04 (spec: docs/superpowers/specs/2026-12-03-ci-journeys-phase2-design.md)

### A workflow that writes nothing declares top-level `permissions: contents: read`
The token of such a workflow can read the repository and nothing else. A job that needs more declares it for itself. See `.github/workflows/chart-render.yaml:18-19` and `test.yaml:25-26` (set per job).
**Confirmed:** 2026-12-04 (spec: docs/superpowers/specs/2026-12-03-ci-journeys-phase2-design.md)

### Shell scripts are tested by `test-*.sh` or `*.test.sh` files that run the real script against stubs on `PATH` and temp trees, with no cluster and no network
Each test runs the real script with stub commands first on `PATH` and a temporary tree for its files, so it needs no cluster and no network. See `dev/nic/tests/run.sh` and `dev/nic/tests/test-*.sh`, `tests/journeys/tests_lib/run-suite.test.sh:1-40` and `dev/tests/profile-check-branch.test.sh`.
**Confirmed:** 2026-12-04 (spec: docs/superpowers/specs/2026-12-03-ci-journeys-phase2-design.md)

### Each Go service is its own module at the repo root and reaches common code through `shared/`
`key-manager/`, `openmeter-setup/` and `usage-console/server/` each have their own `go.mod`, and common code (`shared/oidc`, `shared/openmeterapi`) is a third module they require, so a service imports another's code only through `shared/`. See `key-manager/go.mod`, `shared/go.mod` and `shared/openmeterapi/client.go`.
**Confirmed:** 2026-12-10 (spec: nebari-dev/tapas docs/superpowers/specs/2026-12-10-per-person-model-cost-design.md)

### A key-manager setting is an `LLM_*` environment variable read once in `main.go`, set on the Deployment from a chart value
`key-manager/cmd/main.go` reads each `LLM_*` variable once at start (`getEnvOrDefault` or `os.Getenv`) and passes the values on; the Deployment template sets the variable from a chart value, an optional one only when the value is set. See `key-manager/cmd/main.go:30-53` and `charts/nebari-llm-serving/templates/key-manager-deployment.yaml:65-70`.
**Confirmed:** 2026-12-10 (spec: nebari-dev/tapas docs/superpowers/specs/2026-12-10-per-person-model-cost-design.md)

### Key-manager handlers are stdlib `http.ServeMux` routes on a `Handler` that depends on narrow interfaces; errors are plain-text `http.Error`
`api.Handler` holds a `ModelLister` and a `KeyManager`, each an interface of only the methods the handler calls, and registers its routes with `RegisterRoutes(mux)` using method-and-path patterns such as `GET /api/keys`. A failure is `http.Error` with a plain-text message and a status. The key-owner lookup (`key-manager/internal/identity`) follows the same shape. See `key-manager/internal/api/handler.go:30-56`.
**Confirmed:** 2026-12-10 (spec: nebari-dev/tapas docs/superpowers/specs/2026-12-10-per-person-model-cost-design.md)

### A pack pod that calls OpenMeter carries the label `llm.nebari.dev/openmeter-client: "true"`, which the pack's NetworkPolicy admits
OpenMeter's API admits only labelled pods; the pack's policy adds the same label for pods in the operator namespace when OpenMeter runs in another one. The key-manager (customer sync) and the usage collector (ingest) carry it. See `charts/nebari-llm-serving/templates/openmeter-networkpolicy.yaml`, `key-manager-deployment.yaml:21` and `usage-collector.yaml:35`.
**Confirmed:** 2026-12-10 (spec: nebari-dev/tapas docs/superpowers/specs/2026-12-10-per-person-model-cost-design.md)

### The collector pipeline is one Benthos file with a Benthos test file beside it
`usage-collector.yaml` holds the whole pipeline (normalize, identify, events) and `usage-collector_benthos_test.yaml` beside it tests it with the collector's own test command, mocking the key-owner lookup (`make test-usage-collector`). See `charts/nebari-llm-serving/files/usage-collector.yaml` and `charts/nebari-llm-serving/files/usage-collector_benthos_test.yaml`.
**Confirmed:** 2026-12-10 (spec: nebari-dev/tapas docs/superpowers/specs/2026-12-10-per-person-model-cost-design.md)

### Dollars are computed by OpenMeter at query time, one priced feature per model resource over `llm_tokens`
The pack stores no dollar amounts. `openmeter-setup` creates one feature per model resource over the `llm_tokens` meter with an `llm` unit cost, and readers ask OpenMeter's cost query for dollars when they need them, so a price change re-prices past usage. See `openmeter-setup/internal/openmeter/bootstrap.go:91-99` and `usage-console/server/internal/openmeter/usage.go:89-97`.
**Confirmed:** 2026-12-10 (spec: nebari-dev/tapas docs/superpowers/specs/2026-12-10-per-person-model-cost-design.md)
