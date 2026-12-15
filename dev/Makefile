CLUSTER_NAME ?= llm-serving-test

# Host ports (on 127.0.0.1) the gateway NodePorts 30080/30443 are published on.
# kind fixes them at cluster creation. 48xxx avoids the dev scripts' port-forwards.
GATEWAY_HOST_HTTP_PORT ?= 48080
GATEWAY_HOST_HTTPS_PORT ?= 48443

# `make integration-up WITH_OPENMETER=0` brings the kind-dev profile up without
# OpenMeter and the usage console (for benchmarking only; usage is not served).
WITH_OPENMETER ?= 1

# Spend limits (F16, F17): the key manager's limits API and the chart's limit
# checker on the model routes. On by default whenever OpenMeter is, because
# spend comes from it, so `make integration-up && make integration-test` runs
# the whole tier. `make integration-up WITH_LIMITS=0` removes the checker
# again; WITH_LIMITS=1 needs OpenMeter.
WITH_LIMITS ?= $(WITH_OPENMETER)

# `make integration-test FEATURES=F4,F8` runs only those features; empty runs the whole integration tier.
FEATURES ?=

# `make integration-test REPORT_OUT=path` also appends the report to that file
# (CI sets it to the job's step summary); empty adds nothing. Passed to
# run-suite.sh as --report-out by every target that runs the suite.
REPORT_OUT ?=

# The journey suite's pixi environment. User site-packages (~/.local) would
# otherwise shadow the locked packages.
JOURNEYS_PIXI := cd ../tests/journeys && PYTHONNOUSERSITE=1 pixi run --locked

# The NIC release: a non-empty NIC_VERSION from the command line or the
# environment, else the tracked pin nic/nic-version.pin (stripped; missing or
# empty reads as empty), else empty, and resolve-nic-tag.sh takes the latest
# release. Not ?=, which would let a set but empty NIC_VERSION (CI's on PR runs)
# hide the pin; override, so an empty make argument does not hide it either.
# unexport: make 4.4.1 otherwise hands it to every recipe, the tests of the
# tooling included (Q50). It is passed by name, as NIC_VERSION="$(NIC_VERSION)"
# in front of the call, to resolve-nic-tag.sh, write-run-env.sh, the suite runs
# and every recursive make that reads the tag, whose sub-make would otherwise
# read the pin afresh (Q55); never as a make argument (Q56).
override NIC_VERSION := $(or $(strip $(NIC_VERSION)),$(shell cat nic/nic-version.pin 2>/dev/null | tr -d '[:space:]'))
unexport NIC_VERSION
# JOURNEYS_PIXI for the suite runs, which see NIC_VERSION.
JOURNEYS_PIXI_NIC = cd ../tests/journeys && NIC_VERSION="$(NIC_VERSION)" PYTHONNOUSERSITE=1 pixi run --locked

# Every suite run (integration-test and the four feature targets) is one
# `journeys-run` under this checkout's run lock, tests/journeys/results/.run.lock
# (llm_journeys.runlock), held from the profile check to the report. A second
# run started while one is in progress fails at once (the lock step exits 1,
# so make exits 2), before it checks the profile, reinstalls nebari_journeys
# or touches results/ under the first. The kernel drops the lock however a
# run ends.
JOURNEYS_RUN = $(JOURNEYS_PIXI) python -m llm_journeys.runlock results/.run.lock -- env NIC_VERSION="$(NIC_VERSION)" $(MAKE) -C $(CURDIR) --no-print-directory journeys-run

# Pin every kubectl to the local kind cluster's context. Without this, the dev
# targets act on whatever your current kube-context happens to be - which could
# be a remote/production cluster - and would deploy the auth-bypassing dev-mode
# key-manager there. kind names its context "kind-<cluster>".
KUBECTL := kubectl --context kind-$(CLUSTER_NAME)
# The same for helm, which otherwise installs into the current kube-context.
HELM := helm --kube-context kind-$(CLUSTER_NAME)

# Dependency versions live in ../versions.env, the one pin file (CI, the docs
# tests and the published examples read it too). They move together: see the
# comments there. Override one for a single run with e.g. `make setup GIE_VERSION=v1.4.0`.
include ../versions.env

# Helm 4 applies the eg chart's bundled Gateway API CRDs (crds/) server-side.
# Those are the experimental channel, and the safe-upgrades admission policy
# that Gateway API v1.5 installs with the standard channel in `setup` refuses
# experimental CRDs on top of standard ones, so the chart install fails. On
# Helm 4, `setup` therefore applies only Envoy Gateway's own CRDs from the
# chart and installs the chart without its crds/ (and without a second copy of
# the admission policy). Helm 3 skips already-present crds/, so it needs none
# of this - keep it empty there. Empty when helm is missing (setup fails later).
HELM_MAJOR := $(shell helm version --template '{{.Version}}' 2>/dev/null | sed -E 's/^v?([0-9]+).*/\1/')
EG_CHART := oci://docker.io/envoyproxy/gateway-helm
EG_SKIP_BUNDLED_CRDS := $(if $(filter-out 1 2 3,$(HELM_MAJOR)),--skip-crds --set crds.gatewayAPI.safeUpgradePolicy.enabled=false,)

.PHONY: setup teardown build-images load-images deploy integration-up spa-real-auth deploy-operator deploy-key-manager deploy-keycloak apply-test-model apply-passthrough-model create-openrouter-secret run-dev ui test-auth test-model-scope deploy-cnpg usage-e2e usage-tracer usage-forgery-check tracing-e2e tracing-resilience test-usage-collector integration-test journeys-run test-journey-tooling journey-tooling-run profile-check nebari-test nebari-journeys-run nebari-release-test nebari-release-run nebari-up nebari-down nebari-pack nebari-pack-before nebari-pack-apply nebari-pack-after logs-operator logs-key-manager logs-keycloak pf-key-manager pf-keycloak clean help render-pins

help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

render-pins: ## Rewrite the published examples and chart image fields from ../versions.env
	cd ../operator && go run ./cmd/render-pins --root ..

run-dev: ## One-command UI dev environment: cluster + models + port-forward + hot-reload UI server (needs dev/.env with OPENROUTER_API_KEY)
	./run-dev.sh

setup: ## Create kind cluster and install dependencies
	# Idempotent: skip creation if the cluster already exists so a setup that
	# died midway can be re-run without `make teardown` first.
	@kind get clusters | grep -qx $(CLUSTER_NAME) || { \
		command -v envsubst >/dev/null || { echo 'envsubst not found (install gettext)' >&2; exit 1; }; \
		cfg=$$(GATEWAY_HOST_HTTP_PORT=$(GATEWAY_HOST_HTTP_PORT) GATEWAY_HOST_HTTPS_PORT=$(GATEWAY_HOST_HTTPS_PORT) envsubst < kind-config.yaml) && \
		test -n "$$cfg" && printf '%s\n' "$$cfg" | kind create cluster --name $(CLUSTER_NAME) --config -; }
	# cert-manager
	$(KUBECTL) apply -f https://github.com/cert-manager/cert-manager/releases/download/$(CERT_MANAGER_VERSION)/cert-manager.yaml
	$(KUBECTL) -n cert-manager rollout status deployment/cert-manager-webhook --timeout=120s
	# Gateway API CRDs (standard channel).
	$(KUBECTL) apply --server-side --force-conflicts -f https://github.com/kubernetes-sigs/gateway-api/releases/download/$(GATEWAY_API_VERSION)/standard-install.yaml
	# GIE CRDs (includes the graduated inference.networking.k8s.io group)
	$(KUBECTL) apply -f https://github.com/kubernetes-sigs/gateway-api-inference-extension/releases/download/$(GIE_VERSION)/manifests.yaml
	# Envoy AI Gateway first: envoy-gateway's extensionManager below points at
	# the ai-gateway-controller XDS service, so bring it up before reconfiguring
	# envoy-gateway to avoid noisy connection-refused logs during translation.
	$(HELM) upgrade -i aieg-crd oci://docker.io/envoyproxy/ai-gateway-crds-helm --version $(AI_GATEWAY_VERSION) -n envoy-ai-gateway-system --create-namespace
	$(HELM) upgrade -i aieg oci://docker.io/envoyproxy/ai-gateway-helm --version $(AI_GATEWAY_VERSION) -n envoy-ai-gateway-system
	$(KUBECTL) -n envoy-ai-gateway-system wait --timeout=120s deployment/ai-gateway-controller --for=condition=Available
	# Envoy Gateway, wired with the AI Gateway ext_proc extension (enableBackend,
	# extensionManager, backendResources). Without this the per-model routing
	# layer 404s and passthrough upstreams never get a TLS transport socket.
	# ENVOY_PROXY_IMAGE pins the default proxy image to a patched build (#272).
	# Every EnvoyProxy the dev cluster attaches (manifests/envoyproxy.yaml,
	# manifests/gateway-nodeport.yaml, and examples/usage-access-log.yaml from
	# integration-up.sh) sets mergeType: StrategicMerge, so it keeps this default.
	@if [ -n "$(EG_SKIP_BUNDLED_CRDS)" ]; then \
		tmp=$$(mktemp -d) && \
		helm pull $(EG_CHART) --version $(ENVOY_GATEWAY_VERSION) --untar --untardir $$tmp && \
		$(KUBECTL) apply --server-side -f $$tmp/gateway-helm/charts/crds/crds/generated/ && \
		rm -rf $$tmp; \
	fi
	$(HELM) upgrade -i eg $(EG_CHART) --version $(ENVOY_GATEWAY_VERSION) -n envoy-gateway-system --create-namespace $(EG_SKIP_BUNDLED_CRDS) -f eg-extension-values.yaml --set global.images.envoyProxy.image=$(ENVOY_PROXY_IMAGE)
	$(KUBECTL) -n envoy-gateway-system rollout status deployment/envoy-gateway --timeout=120s
	# CRDs (served LLMModels and external-provider PassthroughModels)
	$(KUBECTL) apply -f ../charts/nebari-llm-serving/crds/llmmodel-crd.yaml
	$(KUBECTL) apply -f ../charts/nebari-llm-serving/crds/passthroughmodel-crd.yaml
	# Test Gateways: the EnvoyProxies first, as the GatewayClass and nebari-gateway reference them
	$(KUBECTL) apply -f manifests/envoyproxy.yaml -f manifests/gateway-nodeport.yaml
	$(KUBECTL) apply -f gateways.yaml
	$(MAKE) deploy-cnpg

teardown: ## Delete kind cluster
	kind delete cluster --name $(CLUSTER_NAME)

# Image builds use BuildKit, here and in integration-up.sh; nic/build-images.sh says why.
build-images integration-up: export DOCKER_BUILDKIT := 1
build-images: ## Build all Docker images
	docker build -f ../operator/Dockerfile -t llm-operator:dev ../operator/
	docker build -f ../key-manager/Dockerfile -t llm-key-manager:dev ../
	docker build -t mock-vllm:dev mock-vllm/

load-images: ## Load images into kind
	kind load docker-image llm-operator:dev llm-key-manager:dev mock-vllm:dev --name $(CLUSTER_NAME)

deploy: deploy-operator deploy-key-manager ## Deploy operator and key-manager in dev mode (base manifests; leaves Keycloak and the gateway/usage pieces of integration-up as they are)

integration-up: ## Bring the cluster to the kind-dev profile the journey suite runs on (real auth, mock provider, access log, OpenMeter) and write llm-journeys/provision. WITH_OPENMETER=0 skips OpenMeter; WITH_LIMITS=0 leaves out spend limits
	CLUSTER_NAME=$(CLUSTER_NAME) WITH_OPENMETER=$(WITH_OPENMETER) WITH_LIMITS=$(WITH_LIMITS) GATEWAY_HOST_HTTP_PORT=$(GATEWAY_HOST_HTTP_PORT) GATEWAY_HOST_HTTPS_PORT=$(GATEWAY_HOST_HTTPS_PORT) ./integration-up.sh

profile-check: ## Exit 0 when the kind-dev profile the journey suite needs is complete (runs preflight only; changes nothing)
	$(JOURNEYS_PIXI) python -m llm_journeys.preflight --target kind-dev --kube-context kind-$(CLUSTER_NAME) --gateway-https-port $(GATEWAY_HOST_HTTPS_PORT)

integration-test: ## Run the journey suite's integration tier on kind-dev and report it by feature (FEATURES=F4,F8 narrows it); run make integration-up first, an incomplete profile fails the run
	$(JOURNEYS_RUN) FEATURES=$(FEATURES) REPORT_OUT=$(REPORT_OUT)

# The steps every suite run shares, run only through $(JOURNEYS_RUN), which
# holds the run lock. ENSURE_PROFILE=1 (the four feature targets) first runs
# integration-up when profile-check fails.
journeys-run:
	@test -n "$$LLM_JOURNEYS_RUN_LOCK" || { echo "journeys-run is not a target to run on its own: use make integration-test" >&2; exit 2; }
	$(if $(ENSURE_PROFILE),$(MAKE) --no-print-directory profile-check || $(MAKE) --no-print-directory integration-up)
	tag="$$(NIC_VERSION="$(NIC_VERSION)" nic/resolve-nic-tag.sh)" && $(JOURNEYS_PIXI) ./install-helpers.sh "$$tag"
	$(JOURNEYS_PIXI) python ../../dev/mock-vllm/test_server.py
	$(JOURNEYS_PIXI) pytest tests_lib -W error
	$(JOURNEYS_PIXI_NIC) ./run-suite.sh --tier integration --strict-known-failures $(if $(FEATURES),--feature $(FEATURES)) $(if $(REPORT_OUT),--report-out $(REPORT_OUT)) \
		-- journeys --target=kind-dev --kube-context=kind-$(CLUSTER_NAME) --gateway-https-port=$(GATEWAY_HOST_HTTPS_PORT)

# The tests of the journey tooling, no cluster (CI's tooling job). The locked
# part reinstalls the helpers and runs tests_lib, which the run lock covers;
# profile-check-branch.test.sh runs after the lock is released, as it fails
# when LLM_JOURNEYS_RUN_LOCK is set. Only the tag step sees NIC_VERSION: every
# script test runs without it and without the make variables that would carry
# a make-argument NIC_VERSION into its copied Makefile (Q45, Q56).
SCRIPT_TEST := env -u NIC_VERSION -u MAKEFLAGS -u MAKELEVEL -u MFLAGS bash
test-journey-tooling: ## Run the journey suite's unit tests and the dev script tests (no cluster)
	$(JOURNEYS_PIXI) python -m llm_journeys.runlock results/.run.lock -- env NIC_VERSION="$(NIC_VERSION)" $(MAKE) -C $(CURDIR) --no-print-directory journey-tooling-run
	env -u NIC_VERSION -u MAKEFLAGS -u MAKELEVEL -u MFLAGS -u LLM_JOURNEYS_RUN_LOCK bash tests/profile-check-branch.test.sh

# The locked part of test-journey-tooling, run only through it.
journey-tooling-run:
	@test -n "$$LLM_JOURNEYS_RUN_LOCK" || { echo "journey-tooling-run is not a target to run on its own: use make test-journey-tooling" >&2; exit 2; }
	tag="$$(NIC_VERSION="$(NIC_VERSION)" nic/resolve-nic-tag.sh)" && $(JOURNEYS_PIXI) ./install-helpers.sh "$$tag"
	$(JOURNEYS_PIXI) python ../../dev/mock-vllm/test_server.py
	$(JOURNEYS_PIXI) pytest tests_lib -W error
	$(SCRIPT_TEST) nic/tests/run.sh
	$(SCRIPT_TEST) ../tests/journeys/tests_lib/collect-diagnostics.test.sh
	$(SCRIPT_TEST) ../tests/journeys/tests_lib/install-helpers.test.sh
	$(SCRIPT_TEST) ../tests/journeys/tests_lib/run-suite.test.sh

# The `nebari` profile: a local NIC cluster at the latest NIC release (or
# NIC_VERSION, recorded as a deviation), deployed from nic/nic-config.yaml, the
# config CI hands to deploy-nebari-action unchanged. The run directory .nebari/
# (git-ignored) holds run.env, which every later nebari target reads through
# nic/load-run-env.sh, and the verified nic binary of each tag. After nic
# deploy, nic/wait-nic.sh waits for NIC's Argo CD Applications to converge, as
# deploy-nebari-action's wait does in CI (NIC_WAIT_TIMEOUT seconds, default
# 1200); run.env is written only after it succeeds.
# nic deploy adds the context kind-<project_name> to the kubeconfig in use and
# makes it current, as `kind create cluster` does; run with KUBECONFIG=<file>
# to keep it out of your default kubeconfig. Every later target names the
# context and never uses the current one.
NIC_CONFIG := nic/nic-config.yaml
NIC_RUN_DIR := .nebari

nebari-up: SHELL := /bin/bash
nebari-up: ## Deploy the nebari profile's local NIC cluster (latest NIC release, the tracked pin dev/nic/nic-version.pin, or NIC_VERSION=<tag>) from nic/nic-config.yaml, wait for it to converge (NIC_WAIT_TIMEOUT, 1200 s) and write .nebari/run.env
	@set -euo pipefail; \
	project="$$(yq '.project_name // ""' $(NIC_CONFIG))"; \
	http_port="$$(yq '.cluster.local.http_port // 80' $(NIC_CONFIG))"; \
	https_port="$$(yq '.cluster.local.https_port // 443' $(NIC_CONFIG))"; \
	gitops_dir="$$HOME/.nic/gitops/$$project"; \
	cluster_exists=; \
	if kind get clusters 2>/dev/null | grep -qxF -- "$$project"; then cluster_exists=1; fi; \
	if [ -n "$$cluster_exists" ]; then \
		echo "nebari-up: kind cluster $$project exists; nic deploy reuses it (host ports not checked)"; \
	else \
		if [ -e "$$gitops_dir" ]; then \
			echo "nebari-up: the GitOps dir $$gitops_dir exists but kind cluster $$project does not; nic deploy would reuse that repo and skip writing NIC's manifests for this tag. Remove it for a clean start: rm -rf $$gitops_dir" >&2; \
			exit 1; \
		fi; \
		for port in "$$http_port" "$$https_port"; do \
			if (: <"/dev/tcp/127.0.0.1/$$port") 2>/dev/null; then \
				echo "nebari-up: 127.0.0.1:$$port is taken; the NIC cluster publishes its gateway there. Free it and run again." >&2; \
				exit 1; \
			fi; \
		done; \
	fi; \
	tag="$$(NIC_VERSION="$(NIC_VERSION)" nic/resolve-nic-tag.sh)"; \
	echo "nebari-up: NIC tag $$tag"; \
	if [ -n "$$cluster_exists" ] && [ -e $(NIC_RUN_DIR)/run.env ]; then \
		old_tag="$$(. nic/load-run-env.sh $(NIC_RUN_DIR) && printf '%s' "$$NIC_TAG")"; \
		if [ "$$old_tag" != "$$tag" ]; then \
			echo "nebari-up: kind cluster $$project runs NIC $$old_tag ($(NIC_RUN_DIR)/run.env), not $$tag; nic deploy would keep the $$old_tag platform. Run make nebari-down and remove $$gitops_dir first." >&2; \
			exit 1; \
		fi; \
	fi; \
	rm -f $(NIC_RUN_DIR)/run.env; \
	nic="$$(nic/install-nic.sh "$$tag" $(NIC_RUN_DIR)/nic/$$tag)"; \
	"$$nic" deploy -f $(NIC_CONFIG); \
	nic/wait-nic.sh "kind-$$project"; \
	nic/write-run-env.sh "$$tag" $(NIC_CONFIG) $(NIC_RUN_DIR) "$(NIC_VERSION)"; \
	echo "nebari-up: wrote $(NIC_RUN_DIR)/run.env:"; \
	cat $(NIC_RUN_DIR)/run.env

nebari-down: SHELL := /bin/bash
nebari-down: ## Destroy the nebari profile's NIC cluster (nic destroy at the tag in .nebari/run.env) and remove .nebari/run.env; ~/.nic/gitops/<project> is left in place
	@set -euo pipefail; \
	project="$$(yq '.project_name // ""' $(NIC_CONFIG))"; \
	. nic/load-run-env.sh $(NIC_RUN_DIR) || { \
		echo "nebari-down: without run.env there is no NIC tag to destroy with. nebari-up writes it only once the cluster has converged, so a failed nic deploy or wait leaves none. To remove such a cluster by hand: kind delete cluster --name $$project && rm -rf $$HOME/.nic/gitops/$$project" >&2; \
		exit 1; \
	}; \
	if [ "$$project" != "$$NIC_PROJECT" ]; then \
		echo "nebari-down: $(NIC_RUN_DIR)/run.env records project $$NIC_PROJECT but $(NIC_CONFIG) names $$project; not destroying either" >&2; \
		exit 1; \
	fi; \
	nic="$$(nic/install-nic.sh "$$NIC_TAG" $(NIC_RUN_DIR)/nic/$$NIC_TAG)"; \
	"$$nic" destroy -f $(NIC_CONFIG) --auto-approve; \
	rm -f $(NIC_RUN_DIR)/run.env; \
	echo "nebari-down: the GitOps dir $$NIC_GITOPS_DIR is kept; nebari-up refuses to start while it exists without its cluster. For a clean start: rm -rf $$NIC_GITOPS_DIR"

# `make nebari-pack` installs the pack on the NIC cluster of nebari-up the way
# deploy-nebari-action's add-software-pack does, in three steps that are make
# targets of their own: the phase 2 workflow runs nebari-pack-before, then the
# sub-action in place of nebari-pack-apply, then nebari-pack-after. Each step
# reads .nebari/run.env first. See nic/nebari-pack.sh. PACK_RELEASE=<version>
# (the F13 starting point) installs the published chart at <version>: every
# step first runs nic/pack-release-gate.sh, which refuses unless the tag
# nebari-llm-serving-<version> has a versions.env whose AI_GATEWAY_VERSION and
# GIE_VERSION match the working tree's, and nebari-pack-before also refuses a
# cluster that is not fresh.
PACK_RELEASE ?=

nebari-pack: ## Install the pack on the nebari profile's NIC cluster at the commit (pushed to GitHub, chart and install files clean): before, apply, after
	@PACK_RELEASE="$(PACK_RELEASE)" nic/nebari-pack.sh before
	@PACK_RELEASE="$(PACK_RELEASE)" nic/nebari-pack.sh apply
	@PACK_RELEASE="$(PACK_RELEASE)" nic/nebari-pack.sh after

nebari-pack-before: ## nebari-pack step 1: source check, render, dependencies, overlay and access log (refreshed and waited on), Keycloak group, images, provisioning record
	@PACK_RELEASE="$(PACK_RELEASE)" nic/nebari-pack.sh before

nebari-pack-apply: ## nebari-pack step 2: apply the rendered pack Application with a sync request (CI runs add-software-pack instead)
	@PACK_RELEASE="$(PACK_RELEASE)" nic/nebari-pack.sh apply

nebari-pack-after: ## nebari-pack step 3: mock provider, then a bounded wait that prints the Applications and the deviations and exits 0 (F1 judges convergence)
	@PACK_RELEASE="$(PACK_RELEASE)" nic/nebari-pack.sh after

# `make nebari-test` runs the journey tier on the NIC cluster of nebari-up and
# nebari-pack, under the same run lock as integration-test, reading
# .nebari/run.env first (it stops, naming the file and nic/write-run-env.sh,
# when the file or a key is missing). FEATURES=F1,F3 narrows it. No
# --strict-known-failures (Q105): a listed test that passes is a warning.
# Playwright traces of failed browser tests go to results/playwright/.
nebari-test: ## Run the journey tier on the nebari profile's NIC cluster (FEATURES=F1,F3 narrows it); run make nebari-up nebari-pack first. A known failure that passes is a warning
	$(JOURNEYS_PIXI) python -m llm_journeys.runlock results/.run.lock -- env NIC_VERSION="$(NIC_VERSION)" $(MAKE) -C $(CURDIR) --no-print-directory nebari-journeys-run FEATURES=$(FEATURES) REPORT_OUT=$(REPORT_OUT)

nebari-journeys-run: SHELL := /bin/bash
nebari-journeys-run:
	@test -n "$$LLM_JOURNEYS_RUN_LOCK" || { echo "nebari-journeys-run is not a target to run on its own: use make nebari-test" >&2; exit 2; }
	@set -euo pipefail; \
	. nic/load-run-env.sh $(NIC_RUN_DIR); \
	( $(JOURNEYS_PIXI) ./install-helpers.sh "$$NIC_TAG" ); \
	( $(JOURNEYS_PIXI) pytest tests_lib -W error ); \
	( $(JOURNEYS_PIXI_NIC) ./run-suite.sh --tier journey $(if $(FEATURES),--feature $(FEATURES)) $(if $(REPORT_OUT),--report-out $(REPORT_OUT)) \
		-- journeys --target=nebari --kube-context=kind-$$NIC_PROJECT --tracing=retain-on-failure --output=results/playwright )

# `make nebari-release-test STAGE=before|after` runs one F13 release stage on
# the NIC cluster, under the same run lock: the helpers at NIC_TAG from
# .nebari/run.env, then the release tier with the stage and the state file
# (kept outside results/<stage>/, which a stage run removes). It installs
# nothing on the cluster: nebari-pack PACK_RELEASE=<v> before the first stage
# and a plain nebari-pack between the stages stay separate steps. Local only.
nebari-release-test: ## Run one F13 release stage on the nebari profile's NIC cluster (STAGE=before or after); local only in phase 2
	@case "$(STAGE)" in before|after) ;; *) echo "nebari-release-test: STAGE must be before or after (got '$(STAGE)')" >&2; exit 2 ;; esac
	$(JOURNEYS_PIXI) python -m llm_journeys.runlock results/.run.lock -- env NIC_VERSION="$(NIC_VERSION)" $(MAKE) -C $(CURDIR) --no-print-directory nebari-release-run STAGE=$(STAGE) REPORT_OUT=$(REPORT_OUT)

nebari-release-run: SHELL := /bin/bash
nebari-release-run:
	@test -n "$$LLM_JOURNEYS_RUN_LOCK" || { echo "nebari-release-run is not a target to run on its own: use make nebari-release-test" >&2; exit 2; }
	@set -euo pipefail; \
	. nic/load-run-env.sh $(NIC_RUN_DIR); \
	( $(JOURNEYS_PIXI) ./install-helpers.sh "$$NIC_TAG" ); \
	( $(JOURNEYS_PIXI_NIC) ./run-suite.sh --tier release $(if $(REPORT_OUT),--report-out $(REPORT_OUT)) \
		-- journeys --target=nebari --kube-context=kind-$$NIC_PROJECT --release-stage=$(STAGE) --state results/f13-state.json --tracing=retain-on-failure --output=results/playwright )

spa-real-auth: ## Real-auth mode for the SPA browser login: dev Keycloak with the request-host issuer, key-manager out of dev mode trusting http://localhost:8180 (make deploy reverts)
	CLUSTER_NAME=$(CLUSTER_NAME) ./spa-real-auth.sh

deploy-operator: ## Deploy operator
	$(KUBECTL) apply -f manifests/operator.yaml
	$(KUBECTL) apply -f manifests/cert-manager-config.yaml
	$(KUBECTL) apply -f manifests/webhook.yaml
	$(KUBECTL) -n llm-operator-system rollout status deployment/llm-operator --timeout=60s

deploy-key-manager: ## Deploy key manager (dev mode: auth bypassed, dev identity injected)
	$(KUBECTL) apply -f manifests/key-manager.yaml
	$(KUBECTL) -n llm-operator-system rollout status deployment/llm-key-manager --timeout=60s

deploy-cnpg: ## Install the CloudNativePG operator (as Nebari does), for the bundled OpenMeter's Postgres
	helm upgrade -i cnpg cloudnative-pg --repo https://cloudnative-pg.github.io/charts --version $(CNPG_CHART_VERSION) \
		--kube-context kind-$(CLUSTER_NAME) -n cnpg-system --create-namespace --set image.tag=$(CNPG_IMAGE_TAG) --wait

deploy-keycloak: ## Deploy dev Keycloak (imports the nebari realm)
	$(KUBECTL) create namespace keycloak --dry-run=client -o yaml | $(KUBECTL) apply -f -
	$(KUBECTL) create configmap keycloak-realm-import -n keycloak \
		--from-file=realm-nebari.json=keycloak/realm-nebari.json \
		--dry-run=client -o yaml | $(KUBECTL) apply -f -
	$(KUBECTL) apply -f manifests/keycloak.yaml
	$(KUBECTL) -n keycloak rollout status deployment/keycloak --timeout=180s

apply-test-model: ## Apply served test model (mock vLLM)
	$(KUBECTL) apply -f manifests/test-model.yaml

create-openrouter-secret: ## Create the OpenRouter provider credential (OPENROUTER_API_KEY env var required)
	@test -n "$(OPENROUTER_API_KEY)" || { echo "set OPENROUTER_API_KEY"; exit 1; }
	$(KUBECTL) -n llm-operator-system create secret generic openrouter-api-key \
		--from-literal=apiKey="$(OPENROUTER_API_KEY)" \
		--dry-run=client -o yaml | $(KUBECTL) apply -f -

apply-passthrough-model: ## Apply the OpenRouter PassthroughModel (run create-openrouter-secret first)
	$(KUBECTL) apply -f manifests/passthrough-test-model.yaml

ui: ## Run the React UI dev server against the local cluster (alias for run-dev)
	@echo "The UI is now the React app in ../frontend, served by Vite at http://localhost:5173."
	@echo "Starting the one-command dev environment (cluster + models + API port-forward + Vite)..."
	./run-dev.sh

# The four feature targets run integration-up when profile-check fails, then
# their features through the suite. They leave the cluster on the integration
# profile (no dev mode on exit, Q75): make deploy switches back for run-dev.
test-auth: ## Journey suite F4 (key REST API; the key-manager rejects missing and invalid bearers) on the kind-dev profile, running integration-up first if it is not up; leaves the integration profile (make deploy for dev mode). For the SPA login: make spa-real-auth
	@test -z "$(KEEP_AUTH)" || { echo "KEEP_AUTH is gone: use make spa-real-auth" >&2; exit 1; }
	$(JOURNEYS_RUN) FEATURES=F4 ENSURE_PROFILE=1

test-model-scope: ## Journey suite F8 (per-model API-key scope, client-id anti-spoofing) on the kind-dev profile, running integration-up first if it is not up; leaves the integration profile (make deploy for dev mode)
	$(JOURNEYS_RUN) FEATURES=F8 ENSURE_PROFILE=1

usage-e2e: ## Journey suite F10 and F12 (usage metering and the usage console; network isolation) on the kind-dev profile, running integration-up first if it is not up; leaves the integration profile (make deploy for dev mode)
	$(JOURNEYS_RUN) FEATURES=F10,F12 ENSURE_PROFILE=1

usage-forgery-check: ## Journey suite F14 (callers cannot choose the identity or request id the usage log records) on the kind-dev profile, running integration-up first if it is not up; leaves the integration profile (make deploy for dev mode)
	$(JOURNEYS_RUN) FEATURES=F14 ENSURE_PROFILE=1

tracing-e2e: ## Journey suite F15 (gateway traces and the GenAI token metric reach the collector monitoring/opentelemetry-collector; a caller's trace is continued; no message content) on the kind-dev profile, running integration-up first if it is not up; leaves the integration profile (make deploy for dev mode)
	$(JOURNEYS_RUN) FEATURES=F15 ENSURE_PROFILE=1

tracing-resilience: ## Gateway with the collector deleted or unreachable: models Ready, chat 200, export-failure logging does not scale with request rate (local only, run make integration-up first)
	CLUSTER_NAME=$(CLUSTER_NAME) GATEWAY_HOST_HTTPS_PORT=$(GATEWAY_HOST_HTTPS_PORT) DURATION=$(DURATION) ./tracing-resilience.sh

usage-tracer: ## Web page that sends one request and follows it through the gateway log, collector, Kafka, ClickHouse, OpenMeter and the console, at http://127.0.0.1:18894 (run `make integration-up` first)
	python3 usage-tracer/server.py

test-usage-collector: ## Run the usage collector pipeline tests in the pinned collector image
	docker run --rm -e OPENMETER_URL=http://unused -e PACK_NAMESPACE=llm-system -v "$(CURDIR)/../charts/nebari-llm-serving/files:/t:ro" \
		$(USAGE_COLLECTOR_IMAGE) test /t/usage-collector.yaml

logs-operator: ## Tail operator logs
	$(KUBECTL) -n llm-operator-system logs -f deployment/llm-operator

logs-key-manager: ## Tail key manager logs
	$(KUBECTL) -n llm-operator-system logs -f deployment/llm-key-manager

logs-keycloak: ## Tail Keycloak logs
	$(KUBECTL) -n keycloak logs -f deployment/keycloak

pf-key-manager: ## Port-forward key-manager API to localhost:8080
	$(KUBECTL) -n llm-operator-system port-forward svc/llm-key-manager 8080:8080

pf-keycloak: ## Port-forward Keycloak to localhost:8180
	$(KUBECTL) -n keycloak port-forward svc/keycloak 8180:8080

clean: teardown ## Alias for teardown
