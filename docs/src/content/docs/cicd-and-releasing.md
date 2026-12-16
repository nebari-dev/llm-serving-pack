---
title: CI/CD and Releasing
---
This page documents every GitHub Actions workflow in the repository, the container images they produce, and the release process used to cut new versions. It is aimed at contributors and maintainers.

## Workflows

This section covers the workflows in `.github/workflows/` relevant to CI and releasing. The image build and chart release workflows are thin callers of reusable workflows shared across Nebari packs, defined in [`nebari-dev/.github`](https://github.com/nebari-dev/.github): `pack-build-image.yaml` and `pack-release.yaml`. This repository's own `build-images.yaml` and `release.yaml` files just supply the pack-specific inputs (image names, build contexts, the chart path, which `values.yaml` keys to pin); the actual build, pin, package, and publish steps live in the shared workflows, so every pack that adopts them gets the same behavior and bug fixes.

### Test (`test.yaml`)

**Triggers:** push to `main`, pull requests (any base branch), and merge queue entries (`merge_group`).

Runs these jobs in parallel, among others:

| Job | Component | Command |
|-----|-----------|---------|
| `test-provider-tools` | `dev/providers/` | `python -m unittest discover` |
| `test-operator` | `operator/` | `make test` |
| `test-key-manager` | `key-manager/` | `go test ./...` |
| `test-shared` | `shared/` | `go test -race ./...` |
| `test-usage-console` | `usage-console/` | `go test ./...` in `server/` (the usage pages are tested with `frontend/`) |
| `test-openmeter-setup` | `openmeter-setup/` | `go test ./...` |
| `test-usage-collector` | `dev/` | `make test-usage-collector` (the collector pipeline's tests, run in the pinned collector image) |
| `test-frontend` | `frontend/` | `npm test` (vitest) |
| `e2e-frontend` | `frontend/` | `npm run e2e` (Playwright in Chromium, with the API stubbed, plus axe accessibility checks). A failed run uploads its report as `playwright-report-<run attempt>`, kept for 7 days. |

The Go jobs set up Go from each module's own `go.mod`, so each module pins its own Go version. The versions are coupled, though: a module that `replace`s `shared` or `operator` (`key-manager`, `usage-console/server` and `openmeter-setup` use `shared`; `key-manager` also uses `operator`) needs a `go` line at least as high as that module's, or the build fails with `go: updates to go.mod needed`. Raise them together. The image builds are coupled too: the `golang` builder images in `key-manager/Dockerfile`, `usage-console/Dockerfile` and `openmeter-setup/Dockerfile` run with `GOTOOLCHAIN=local`, so a `go` line above the builder's Go version fails the image build with `go.mod requires go >= …`, even though the unit-test jobs (which take Go from `go.mod`) still pass. Raise the builder pins with the `go` lines. The `key-manager`, `shared`, `usage-console` and `openmeter-setup` jobs also fail on an untidy module (`go mod tidy -diff`), and all but `key-manager` run `go vet`. The `test-frontend` job runs on Node with the `frontend/` npm lockfile.

### Lint (`lint.yaml`)

**Triggers:** push to `main`, pull requests (any base branch), and merge queue entries (`merge_group`).

Runs five parallel jobs:

| Job | Component | Tool |
|-----|-----------|------|
| `lint-operator` | `operator/` | `golangci-lint` v2.4.0 |
| `lint-key-manager` | `key-manager/` | `golangci-lint` v2.15.0 |
| `lint-shared` | `shared/` | `golangci-lint` v2.15.0 |
| `lint-frontend` | `frontend/` | `biome` (`npm run check`) |
| `lint-helm` | `charts/nebari-llm-serving/` | `helm lint` |

The Helm lint job runs `helm lint charts/nebari-llm-serving/` against the chart without any value overrides, so `platform.baseDomain` defaults to empty and any chart template that gates on it must handle the empty case.

### Journeys (`journeys.yaml`)

**Triggers:** every push to a pull request (any base branch), merge queue entries (`merge_group`), and manual `workflow_dispatch`. Run it by hand against a branch with `gh workflow run journeys.yaml --ref <branch>`.

On a pull request it runs `changes`, `tooling`, `integration` and the verdict; the journey job is skipped. In the merge queue it runs every job against the queue's merge commit, the journey job included. A manual run also runs every job, on the chosen ref.

**Inputs** (both optional strings):

| Input | Meaning |
|-------|---------|
| `nic_version` | A NIC release tag such as `v0.19.0`. Empty means the tracked pin, else the latest release. |
| `features` | Feature IDs such as `F1,F3`. Empty means the whole tier. Becomes `FEATURES` of the journey job. |

The workflow declares `permissions: contents: read` and uses no repository secret. Only the steps that call `gh` or the deploy action (the make steps of `tooling` and `integration` that resolve the NIC tag, and the journey job's tag and deploy steps) get `GH_TOKEN: ${{ github.token }}`. Runs of one pull request share a concurrency group (`journeys-<PR number>`, else `journeys-<run id>`) and a new push cancels the older run; manual and merge queue runs are never cancelled.

| Job | Name | Runs when | What it does |
|-----|------|-----------|--------------|
| `changes` | `Changes` | always | Checks out the full history and runs `scripts/docs-only.sh <base> <head>`, writing `true` or `false` to its output `docs_only`. A pull request compares its base and head SHAs, a merge queue entry the queue's base and head SHAs; a manual run passes an empty base, which always prints `false`. |
| `tooling` | `Tooling` | always | `make -C dev test-journey-tooling` (the journey suite's unit tests and the dev script tests; no cluster), then `scripts/tests/test-docs-only.sh` and `scripts/tests/test-journeys-verdict.sh`. It runs even on a docs-only change, because some of its script tests read docs pages. |
| `integration` | `Integration tier` | `docs_only` is not `true` | Prints the versions of `kind`, `helm`, `kubectl`, `docker`, `yq`, `jq` and `envsubst` (all from the runner image) and the disk and memory, then `make -C dev setup`, `make -C dev integration-up` and `make -C dev integration-test`, which appends the suite's report to the job's step summary. Times out after 45 minutes. |
| `journey` | `Journey tier` | not a pull request, and `docs_only` is not `true` | Installs the browsers, prints the same tool versions, resolves the NIC tag, deploys a local NIC cluster with `nebari-dev/deploy-nebari-action` (destroyed in the action's post step when the job ends), asserts that the image tag is the commit under test, prepares the pack, applies the pack Application with the action's `add-software-pack`, waits for it, then runs `make -C dev nebari-test`, which appends the journey tier's report to the step summary. Times out after 100 minutes. |
| `verdict` | `User journeys`, or `Journeys (manual)` on a manual run | always, after the four jobs above | Runs `scripts/journeys-verdict.sh <event>` on the results of the four jobs. See [The `User journeys` check](#the-user-journeys-check). |

The `tooling`, `integration` and `journey` jobs install the suite's pixi environment from `tests/journeys/pixi.toml` with `prefix-dev/setup-pixi`, using pixi v0.84.2 (pinned in the workflow, the same version as `model-downloader/pixi.toml`) and locked to `tests/journeys/pixi.lock`, cached on that lock. Each job resolves the NIC tag once, in this order: a non-empty `nic_version` input, else the tracked pin `dev/nic/nic-version.pin`, else the latest NIC release. Pull request and merge queue runs have no input, so they use the pin when it is set and the latest release when it is empty. The input reaches only the step that resolves the tag (the make step in `tooling` and `integration`, the tag step in `journey`), as that step's `NIC_VERSION`, never the job's environment. A pinned or overridden tag is shown as a deviation in the report, and the journey job also writes the tag to its step summary.

**Artifacts:** the `integration` and `journey` jobs upload `tests/journeys/results/` (the JUnit file, `run-info.json` and `diagnostics/`; for the journey job also the Playwright traces of a failed browser test) as `integration-results-<run attempt>` and `journey-results-<run attempt>`, even when an earlier step failed. Artifacts expire after 7 days. Download one with `gh run download <run id>`. The traces hold the scratch password, the minted API key and bearer tokens of that run's cluster, which no longer exists once the job ends.

#### The `User journeys` check

One job, `verdict`, gives the workflow's verdict. It runs on every event, even when an earlier job failed, and passes only when each of the other four jobs ended as allowed:

| Job | Accepted results |
|-----|------------------|
| `changes` | `success` |
| `tooling` | `success` |
| `integration` | `success`; `skipped` only on a docs-only change |
| `journey` | `success`; `skipped` only on a pull request or a docs-only change |

Anything else, `failure` and `cancelled` included, fails it, with one line per refused job. So on a pull request push `User journeys` passes when `changes`, `tooling` and `integration` passed (the journey job is skipped on purpose); in the merge queue it also needs the journey job to pass.

On a pull request and in the merge queue the job reports as `User journeys`, the name the ruleset of `main` requires. A manual run reports as `Journeys (manual)` and never posts a `User journeys` check: a manual run reports on the head commit of the dispatched branch, which can be an open pull request's head, so it must not pass or fail that pull request's check. Use a manual run to try a NIC release with `nic_version`, or a subset of the journey tier with `features`; to change the NIC release every pull request and queue run uses, edit the tracked pin `dev/nic/nic-version.pin`.

### Merge queue and landing a change

`main` has a merge queue (squash merges, one entry at a time). Merging a pull request, or running `gh pr merge --auto` on it, puts it in the queue instead of merging it directly. The queue builds a merge commit of the pull request on top of `main` and runs `Lint`, `Test` and `Journeys` on it, the journey tier included; one entry takes about 45 minutes. A docs-only change skips the integration and journey jobs (see the verdict table above), so its entry is much faster. When every required check passes, the entry lands as one squashed commit. A failed entry is removed from the queue; fix the cause, push, and queue the pull request again. The required checks are 14 of the jobs of `lint.yaml` and `test.yaml` (all but `AI Gateway chart render determinism`, `End-to-end test frontend` and the limit-checker jobs) and `User journeys`.

Auto-merge is enabled on the repository, so `gh pr merge --auto` waits for the required checks and approvals and then queues the pull request.

Rollout note: a pull request opened before the queue existed needs a push, or a merge of `main` into its branch, before it can be queued.

#### Landing a stack

A stack lands one pull request at a time. Run `gh stack merge` to queue the bottom pull request, and run it again after each one lands (about 45 minutes per pull request, one commit per pull request on `main`). For a large stack, fold it into the bottom pull request instead: merge the upper pull requests into the bottom one's branch and queue only the bottom pull request (one run, one squashed commit, the upper pull requests closed).

Expect to need a fresh approval on each upper pull request after the one below it lands, because the ruleset sets `require_extra_approval_for_unattributed_changes`. This is an expectation, not a confirmed behavior: the first real stack will show whether it happens, and this page should be corrected then.

#### When a NIC release breaks the suite

The `tooling`, `integration` and `journey` jobs install `nebari_journeys` at the latest NIC release, and the journey job deploys that release. A NIC release that changes those helpers or does not converge fails those jobs on every open pull request and every queue entry, and because `User journeys` fails with them, no pull request can be queued. The lever is the tracked pin `dev/nic/nic-version.pin`:

1. A small pull request sets the pin to the previous NIC release. It passes the queue because its own checks already use the pin, and from then on unrelated pull requests can land.
2. The pull request that fixes the suite for the new release also empties the pin, so its checks and its queue run use the latest release, never the pinned one.
3. When the release itself is broken and there is nothing to fix here, the pin stays until NIC ships a fix, and the pull request that empties the pin is the test.

A failure of `gh release view` (a GitHub API error) fails the same jobs until it passes. The bypass actors of the ruleset (organization admins always, the repository role for pull requests) remain the last resort.

#### The ruleset file

`.github/rulesets/main.json` is the body of the `main` ruleset, generated from the live ruleset and applied by a maintainer; no workflow applies it. See the "Ruleset of `main`" entry in `docs/architecture/contracts.md` for how it is generated, checked and applied.

### Build Images (`build-images.yaml`)

**Triggers:** push to `main` touching `operator/`, `key-manager/`, `frontend/`, `model-downloader/`, `usage-console/`, `openmeter-setup/`, `shared/`, the workflow file itself, or `charts/nebari-llm-serving/Chart.yaml`; pull requests touching those same component paths (builds the image but does not push it; chart-only PRs do not trigger a build); manual `workflow_dispatch`.

The `Chart.yaml` path is in the push trigger for a specific reason: a release is cut by bumping `version` in that file (see [Releasing](#releasing)), and the release workflow pins the release commit's images to `sha-<that commit>`. Triggering a build on the same push that cuts the release ensures those shas exist. `shared/` is in both triggers because the key-manager, usage-console and openmeter-setup images build from the repo root and compile the `shared` Go module into their binaries.

Each of the six images (operator, model-downloader, key-manager, frontend - React SPA served by nginx, usage-console and openmeter-setup) has its own job in `build-images.yaml`, and each job is a one-line call into the shared `pack-build-image.yaml` workflow, passing the image name, build context, and Dockerfile path. The shared workflow does the actual work: it builds with Docker Buildx and, on a push, pushes the image to two registries:

| Image | Build context | Dockerfile |
|-------|--------------|------------|
| `operator` | `operator/` | `operator/Dockerfile` |
| `model-downloader` | `model-downloader/` | `model-downloader/Dockerfile` |
| `key-manager` | `.` (repo root) | `key-manager/Dockerfile` |
| `frontend` | `frontend/` | `frontend/Dockerfile` |
| `usage-console` | `.` (repo root) | `usage-console/Dockerfile` |
| `openmeter-setup` | `.` (repo root) | `openmeter-setup/Dockerfile` |

- GitHub Container Registry, as `ghcr.io/nebari-dev/llm-serving-pack/<image>`
- Quay, as `quay.io/nebari/llm-serving-pack-<image>`

`docker/metadata-action` derives the tags automatically:

| Condition | Tag applied |
|-----------|------------|
| Any push (or manual dispatch) | `sha-<short SHA>` |
| Push to the default branch (`main`) | also `latest` |

Pull request builds always run with pushing disabled, so a PR proves the image builds without publishing anything under that PR's commit.

Authentication uses the workflow's automatic `GITHUB_TOKEN` for GHCR (`packages: write`) and the `QUAY_TOKEN` and `QUAY_USERNAME` secrets for Quay.

Nothing here produces a version-numbered tag. On `main`, the chart's `values.yaml` hardcodes `tag: "latest"` for the operator, key-manager, frontend, and model-downloader images, and leaves `openmeter.setup.image.tag` and `openmeter.console.image.tag` empty. The chart refuses to render with `openmeter.enabled` until those two are set. Both are deliberate, and covered in [Chart Versioning](#chart-versioning) and [Releasing](#releasing) below.

### Release Chart (`release.yaml`)

**Triggers:** push to `main` that touches `charts/nebari-llm-serving/Chart.yaml`.

This is the workflow that actually cuts a release. It is a thin caller of the shared `pack-release.yaml` workflow: `release.yaml` just tells it which chart to package (`charts/nebari-llm-serving`), what to call it (`nebari-llm-serving`), and which `values.yaml` keys hold image tags that need to be pinned (`operator.image.tag`, `keyManager.image.tag`, `frontend.image.tag`, `modelDownloader.image.tag`, `openmeter.setup.image.tag`, `openmeter.console.image.tag`). The full mechanics of what the shared workflow does are described in [Releasing](#releasing) below.

### Docs (`docs.yml`)

**Triggers:** push to `main` and pull requests touching `docs/**`, `scripts/check-links.sh`, or the workflow file itself; manual `workflow_dispatch`.

A single **`docs`** job on Node 22 (npm cache keyed on `docs/package-lock.json`): runs `npm ci`, installs Playwright Chromium (needed to render Mermaid diagrams to SVG at build time), runs `npm test`, then computes the correct `site` and `base` values (production: `https://packs.nebari.dev` + `/llm-serving-pack/`; preview: `https://<alias>.llm-serving-pack.pages.dev` + `/`). It then runs `npm run build` and validates internal links by running `scripts/check-links.sh` (with `SKIP_BUILD=1`) against the built `docs/dist`.

For non-fork PRs and pushes to `main`, the job deploys to Cloudflare Pages via `cloudflare/wrangler-action`. On pull requests from the same repo, a sticky comment is posted with the preview URL (`pages-deployment-alias-url`). Fork PRs run the build and link-check but skip deploy (secrets are unavailable).

### Docs preview cleanup (`docs-preview-cleanup.yml`)

**Triggers:** a pull request closing (merged or not).

When a PR closes, this workflow deletes the Cloudflare Pages **preview** deployments for that PR's branch (via the Pages API, matched by branch and filtered to the preview environment). Direct Upload deploys are not tied to the git branch lifecycle, so without this, preview deployments would linger after the branch is gone. Fork PRs are skipped (no preview, no secrets).

### Add to Project (`add-to-project.yaml`)

**Triggers:** new issues opened, new pull requests opened (`pull_request_target`, so fork PRs are added too).

A single job uses `actions/add-to-project` to automatically add newly opened issues and PRs to the project board. The board URL is read from the `PROJECT_BOARD_URL` repository variable; a personal access token stored in `ADD_TO_PROJECT_PAT` authorises the action. The PR trigger is `pull_request_target` because GitHub withholds variables and secrets from `pull_request` runs on fork PRs. That is safe only while the job never checks out or runs the PR's code.

## Container Images

The six images built by `build-images.yaml` and their roles in the pack:

| Image | Purpose |
|-------|---------|
| `ghcr.io/nebari-dev/llm-serving-pack/operator` | Kubernetes controller that reconciles `LLMModel` CRs |
| `ghcr.io/nebari-dev/llm-serving-pack/model-downloader` | Init container that downloads model weights into a PVC before the serving pod starts |
| `ghcr.io/nebari-dev/llm-serving-pack/key-manager` | Key manager REST API for managing per-user API keys |
| `ghcr.io/nebari-dev/llm-serving-pack/frontend` | LLM serving pack React UI (nginx) - serves the SPA and proxies `/api` to the key-manager |
| `ghcr.io/nebari-dev/llm-serving-pack/usage-console` | The read-only usage API over OpenMeter, deployed by the bundled OpenMeter subchart; the web app's usage pages read it |
| `ghcr.io/nebari-dev/llm-serving-pack/openmeter-setup` | The OpenMeter subchart's setup Jobs: the ClickHouse password Secret, and the bootstrap that creates a priced feature per model and the manual price overrides |

A seventh image, `ghcr.io/llm-d/llm-d-cuda`, is the upstream llm-d GPU serving image. Its version is set in `values.yaml` under `defaults.serving.image` and is not built by this repository. See the [llm-d project](https://github.com/llm-d/llm-d) for its release history.

## Chart Versioning

The Helm chart lives at `charts/nebari-llm-serving/` and has two version fields in `Chart.yaml`:

- **`version`** - the chart packaging version (SemVer). Bumping this field and merging the change to `main` is what cuts a release; see [Releasing](#releasing) below.
- **`appVersion`** - the application version string. The chart only uses it to set the `app.kubernetes.io/version` label on the resources it renders. It has no effect on which image gets deployed.

Both fields are conventionally bumped together (e.g. to `0.1.0-alpha.9`), but only `version` drives the release automation. `Chart.yaml` on `main` always holds the current version.

Image tags are not derived from `appVersion`, and they are not hand-edited in the repository either. On `main`, the operator, key manager, frontend and model downloader tags in `values.yaml` are `latest`, and the two OpenMeter subchart tags (`openmeter.setup.image.tag`, `openmeter.console.image.tag`) are empty, on purpose: the real, immutable tag only gets written when a release is packaged, and that step never touches the repo tree. See [Releasing](#releasing) for where that pinning happens.

## Releasing

Cutting a release is one action: open a pull request that bumps `version` in `charts/nebari-llm-serving/Chart.yaml`, and merge it. Everything else is automatic - no git tag to push by hand, no editing image tags, no release step that happens outside a PR merged to `main`.

If a change requires more than the [routine upgrade steps](/upgrading/#routine-upgrade), add an entry under [Release-specific steps](/upgrading/#release-specific-steps) in the pull request that introduces the change. The release pull request should confirm that all required entries are present.

**What happens when that PR merges:**

The merge commit (the `Chart.yaml` bump) touches a path that both `build-images.yaml` and `release.yaml` watch, so it triggers both workflows in parallel:

1. `build-images.yaml` builds images for the merge commit and pushes them to `ghcr.io` and `quay.io`, tagged `sha-<short>` (see [Build Images](#build-images-build-imagesyaml) above). This is what guarantees the sha the release pins in the next step actually has matching images.
2. `release.yaml` runs. It reads the new `version` from `Chart.yaml`, pins that exact sha into the six image tags in the chart's `values.yaml` (operator, key manager, frontend, model downloader, and the OpenMeter subchart's setup and console), packages the chart with `helm package`, and creates a GitHub Release tagged `nebari-llm-serving-<version>` with auto-generated notes and the packaged chart attached. It then opens a pull request that syncs the pinned chart source to `nebari-dev/helm-repository`; once that PR merges, the chart is published to `oci://quay.io/nebari/charts/nebari-llm-serving`.
3. A pre-release version (anything with a `-` in it, e.g. `0.2.0-alpha.1`) is marked as a pre-release on the GitHub Release automatically.

There is no hard gate between the two workflows in v1: `release.yaml` does not wait for `build-images.yaml` to finish before pinning shas. In practice both jobs kick off from the same push and finish close together. If the image build for that commit fails or lags, the release still pins the sha, and that failure is visible immediately: the `build-images.yaml` run shows red, and any deploy of that version fails to pull the missing image. The fix is to re-cut the release (bump `version` again) once the underlying build issue is resolved, rather than to retroactively patch a published chart.

**Why `values.yaml` on `main` shows `tag: "latest"`:** the tag floats on purpose. Pinning happens in step 2 above, when a version is packaged, not in the repository tree. The published chart, not the source, is the pinned record of what a given version actually runs. To see exactly which image shas a released version deploys:

```
helm show values oci://quay.io/nebari/charts/nebari-llm-serving --version <version>
```

**Reproducibility:** installing a given `--version` always deploys the same shas, because those shas are baked into the packaged chart rather than read live from `main`. Re-running the release pipeline for a version that has already been released is a no-op: it checks whether a GitHub Release for that chart and version already exists, and skips everything if so.

To install a released version, see the [Installation](/installation/) guide. To work with a local development build, which reads `values.yaml` as committed (so `latest`-tagged images), see the [Local Development](/local-development/) page.

## Installing a released chart directly

The [Installation](/installation/) guide's ArgoCD Application is the recommended path on Nebari - it keeps the release version under GitOps and gets you `selfHeal`/drift correction for free. For a local or manual install (testing a release, a non-ArgoCD cluster, or just poking around), install the published chart directly with `helm install`:

```bash
# From the OCI registry (no repo add needed):
helm install nebari-llm-serving \
  oci://quay.io/nebari/charts/nebari-llm-serving --version <version> \
  -n nebari-llm-serving-system --create-namespace -f my-values.yaml

# Or via the Helm repo index:
helm repo add nebari https://raw.githubusercontent.com/nebari-dev/helm-repository/gh-pages/
helm repo update
helm install nebari-llm-serving nebari/nebari-llm-serving --version <version> \
  -n nebari-llm-serving-system --create-namespace -f my-values.yaml
```

Replace `<version>` with a released version (the newest is on the repository's Releases page). Both forms install the same packaged chart with the same pinned image shas (see [Releasing](#releasing) above); `my-values.yaml` should set at least `platform.baseDomain` and the other required values covered in [Configuration](/configuration/).

For later upgrades, follow the [routine upgrade steps](/upgrading/#routine-upgrade): `helm upgrade` does not update the chart's CRDs.

## Known Gaps

- There is no chart-testing (`ct lint`) step that validates the chart against multiple Kubernetes versions. Contributions adding `helm/chart-testing-action` are welcome.
