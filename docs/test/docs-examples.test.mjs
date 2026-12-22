import { describe, it, expect } from 'vitest';
import { readFileSync, existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import * as yaml from 'js-yaml';

const docs = (name) =>
  fileURLToPath(new URL(`../src/content/docs/${name}`, import.meta.url));
const example = (name) =>
  fileURLToPath(new URL(`../../examples/${name}`, import.meta.url));

export const readPage = (name) => readFileSync(docs(name), 'utf8');
export const readExample = (name) => readFileSync(example(name), 'utf8');

describe('architecture: PassthroughModel embed', () => {
  it('uses themed code blocks with captions for both provider examples', () => {
    const page = readPage('architecture.mdx');
    expect(page).toContain("import Code from '../../components/ExampleCode.astro'");
    expect(page).not.toContain('astro:components');
    for (const [binding, filename] of [
      ['passthroughExample', 'passthrough-openrouter.yaml'],
      ['bedrockExample', 'passthrough-bedrock.yaml'],
    ]) {
      expect(page).toContain(`<Code code={${binding}} lang="yaml" title="examples/${filename}" />`);
    }
  });

  it('adapts imported example code to the selected site theme', () => {
    const component = readFileSync(new URL('../src/components/ExampleCode.astro', import.meta.url), 'utf8');
    expect(component).toContain("themes={{ light: 'github-light-default', dark: 'github-dark-default' }}");
    expect(component).toContain("[data-theme='dark']");
    expect(component).toContain('var(--shiki-dark)');
    expect(component).toContain('<figcaption>{title}</figcaption>');
  });

  it('is an .mdx page that embeds the real example file', () => {
    expect(existsSync(docs('architecture.mdx'))).toBe(true);
    const page = readPage('architecture.mdx');
    expect(page).toMatch(
      /import\s+\w+\s+from\s+'\.\.\/\.\.\/\.\.\/\.\.\/examples\/passthrough-openrouter\.yaml\?raw'/,
    );
    expect(page).toMatch(/<Code\s+code=\{/);
  });

  it('does not keep an inline duplicate of the manifest', () => {
    const page = readPage('architecture.mdx');
    // No fenced yaml block declaring the kind should remain on the page.
    expect(page).not.toMatch(/```yaml[\s\S]*kind:\s*PassthroughModel/);
  });
});

describe('ExampleCode adoption', () => {
  it('every page embedding examples uses ExampleCode, not astro:components', () => {
    for (const name of [
      'architecture.mdx',
      'bedrock.mdx',
      'configuration.mdx',
      'quickstart.mdx',
      'self-hosted.mdx',
      'shared-storage.mdx',
    ]) {
      const page = readPage(name);
      expect(page).toContain("import Code from '../../components/ExampleCode.astro'");
      expect(page).not.toContain('astro:components');
    }
  });
});

describe('new example manifests', () => {
  it('minimal.yaml uses the operator namespace the webhook requires', () => {
    const m = readExample('models/minimal.yaml');
    expect(m).toMatch(/namespace:\s*nebari-llm-serving-system/);
    expect(m).toMatch(/kind:\s*LLMModel/);
    expect(m).not.toMatch(/namespace:\s*llm-serving\b/);
  });

  it('advanced-scheduling.yaml demonstrates all spec.advanced escape hatches', () => {
    const m = readExample('models/advanced-scheduling.yaml');
    for (const field of ['nodeSelector', 'tolerations', 'affinity', 'extraArgs', 'extraEnv']) {
      expect(m).toContain(field);
    }
  });
});

describe('quickstart', () => {
  it('has a Route to an external provider section that embeds the example', () => {
    const page = readPage('quickstart.mdx');
    expect(page).toMatch(/##\s+Route to an external provider/);
    expect(page).toMatch(
      /import\s+\w+\s+from\s+'\.\.\/\.\.\/\.\.\/\.\.\/examples\/passthrough-openrouter\.yaml\?raw'/,
    );
    expect(page).toMatch(/kubectl create secret generic openrouter-api-key/);
    expect(page).toMatch(/llm\.[^\s]*\/v1\/chat\/completions/);
  });

  it('shows how to create the hf-token secret inline where authSecretName appears', () => {
    const page = readPage('quickstart.mdx');
    expect(page).toMatch(/kubectl create secret generic hf-token/);
    expect(page).toMatch(/HF_TOKEN/);
  });
});

describe('configuration', () => {
  it('documents every PassthroughModel field', () => {
    const page = readPage('configuration.mdx');
    expect(page).toMatch(/##\s+PassthroughModel CRD reference/);
    for (const f of [
      'provider.hostname', 'provider.port', 'provider.schemaVersion',
      'provider.credentialSecretName', 'models.catchAll', 'models.declared',
      'provider.backend', 'provider.backend.bedrock.region',
      'provider.credential', 'provider.tls.caConfigMapName', 'access', 'endpoints',
    ]) {
      expect(page).toContain(f);
    }
  });

  it('documents the Bedrock workload-identity example', () => {
    const page = readPage('configuration.mdx');
    const example = readExample('passthrough-bedrock.yaml');
    expect(page).toContain('examples/passthrough-bedrock.yaml?raw');
    expect(example).toContain('type: Bedrock');
    expect(example).toContain('type: WorkloadIdentity');
  });

  it('embeds minimal and advanced examples instead of inlining them', () => {
    const page = readPage('configuration.mdx');
    expect(page).toMatch(/examples\/models\/minimal\.yaml\?raw/);
    expect(page).toMatch(/examples\/models\/advanced-scheduling\.yaml\?raw/);
    // the broken hand-written minimal manifest is gone
    expect(page).not.toMatch(/namespace:\s*llm-serving\b/);
  });
});

describe('self-hosted', () => {
  it('embeds the llama.cpp example, which trusts a CA ConfigMap', () => {
    const page = readPage('self-hosted.mdx');
    const example = readExample('passthrough-llamacpp.yaml');
    expect(page).toContain('examples/passthrough-llamacpp.yaml?raw');
    expect(page).not.toMatch(/```yaml[\s\S]*kind:\s*PassthroughModel/);
    expect(example).toMatch(/namespace:\s*nebari-llm-serving-system/);
    expect(example).toMatch(/caConfigMapName:\s*\S+/);
  });

  it('keeps the llama-server alias and the declared model id in step', () => {
    const page = readPage('self-hosted.mdx');
    const example = readExample('passthrough-llamacpp.yaml');
    const alias = page.match(/--alias\s+(\S+)/)[1];
    expect(example).toMatch(new RegExp(`declared:[\\s\\S]*-\\s+${alias}\\b`));
    for (const flag of ['--ssl-cert-file', '--ssl-key-file', '--api-key-file']) {
      expect(page).toContain(flag);
    }
  });
});

describe('shared-storage', () => {
  it('embeds complete OCI and gated-HF manifests', () => {
    const page = readPage('shared-storage.mdx');
    expect(page).toMatch(/examples\/models\/oci-model\.yaml\?raw/);
    expect(page).toMatch(/examples\/models\/devstral-small\.yaml\?raw/);
  });

  it('devstral example header comment uses the operator namespace', () => {
    const m = readExample('models/devstral-small.yaml');
    expect(m).not.toMatch(/create secret generic hf-token -n llm-serving\b/);
  });
});

describe('troubleshooting', () => {
  it('has an external-provider (PassthroughModel) failure section', () => {
    const page = readPage('troubleshooting.md');
    expect(page).toMatch(/PassthroughModel|external provider/i);
    expect(page).toMatch(/ApplyFailed/);
    expect(page).toMatch(/credentialSecretName/);
    expect(page).toMatch(/catch-all|catchAll/i);
  });
});

describe('manifest reconciliation (NIC source of truth)', () => {
  it('argocd-application.yaml uses the published OCI chart (0.3.0-rc.1) + NIC clusterIssuer + longhorn', () => {
    const m = readExample('argocd-application.yaml');
    expect(m).toMatch(/repoURL:\s*quay\.io\/nebari\/charts\b/);
    expect(m).toMatch(/chart:\s*nebari-llm-serving\b/);
    expect(m).toMatch(/targetRevision:\s*"0\.3\.0-rc\.1"/);
    expect(m).toMatch(/clusterIssuer:\s*letsencrypt-issuer\b/);
    expect(m).toMatch(/storageClassName:\s*longhorn\b/);
    expect(m).not.toMatch(/path:\s*charts\/nebari-llm-serving\b/);
    expect(m).not.toMatch(/v0\.1\.0-alpha\.7\b/);
    expect(m).not.toMatch(/letsencrypt-production\b/);
  });
  it('nvidia-gpu-operator.yaml uses the documented v25.10.1', () => {
    const m = readExample('nvidia-gpu-operator.yaml');
    expect(m).toMatch(/targetRevision:\s*v25\.10\.1\b/);
    expect(m).not.toMatch(/v26\.3\.0\b/);
  });
  it('ai-gateway-prereqs.yaml drops the oci:// prefix (NIC form)', () => {
    const m = readExample('ai-gateway-prereqs.yaml');
    expect(m).not.toMatch(/oci:\/\//);
    expect(m).toMatch(/repoURL:\s*docker\.io\/envoyproxy\b/);
  });
  it('ai-gateway-prereqs.yaml carries all three prerequisites with nothing to fill in', () => {
    const m = readExample('ai-gateway-prereqs.yaml');
    // One file, three Applications: the AI Gateway CRDs, the GIE CRDs, the controller.
    expect(m).toMatch(/name:\s*envoy-ai-gateway-crds\b/);
    expect(m).toMatch(/name:\s*gateway-api-inference-extension\b/);
    expect(m).toMatch(/name:\s*envoy-ai-gateway$/m);
    expect(loadAllYaml(m).filter((d) => d.kind === 'Application')).toHaveLength(3);
    // Packs go in nebari-apps; foundational refuses their sources (NIC #481).
    expect(m).not.toMatch(/project:\s*foundational\b/);
    expect(m).toMatch(/project:\s*nebari-apps\b/);
    // The point of the file: applied as-is, so no placeholder may survive.
    expect(m).not.toMatch(/<[a-z0-9_-]+>/);
    // The GIE CRDs come from upstream's own kustomize dir, not a hand-authored
    // one in the user's repo - that is what removed the placeholders.
    expect(m).toMatch(/repoURL:\s*https:\/\/github\.com\/kubernetes-sigs\/gateway-api-inference-extension\b/);
    expect(m).toMatch(/path:\s*config\/crd\b/);
  });
  it('ai-gateway-prereqs.yaml does not prune the CRD-owning Applications', () => {
    // Pruning a CRD deletes every CR of that kind cluster-wide, so the two
    // CRD Applications must stay prune: false while the controller prunes.
    const docs = readExample('ai-gateway-prereqs.yaml').split(/^---$/m);
    // Anchored to end of line: a \b after "envoy-ai-gateway" also matches
    // inside "envoy-ai-gateway-crds", which would pick the wrong document.
    const appFor = (name) => docs.find((d) => new RegExp(`name: ${name}$`, 'm').test(d));
    expect(appFor('envoy-ai-gateway-crds')).toMatch(/^\s+prune:\s*false$/m);
    expect(appFor('gateway-api-inference-extension')).toMatch(/^\s+prune:\s*false$/m);
    expect(appFor('envoy-ai-gateway')).toMatch(/^\s+prune:\s*true$/m);
    // The same, read as YAML.
    const prune = (name) => findApp(exampleApps(), name).spec.syncPolicy.automated.prune;
    expect(prune('envoy-ai-gateway-crds')).toBe(false);
    expect(prune('gateway-api-inference-extension')).toBe(false);
    expect(prune('envoy-ai-gateway')).toBe(true);
  });
  it('ai-gateway-prereqs.yaml pins the GIE CRDs at GIE_VERSION from versions.env', () => {
    const gie = findApp(exampleApps(), 'gateway-api-inference-extension');
    expect(gie.spec.source.targetRevision).toBe(pinFromVersionsEnv('GIE_VERSION'));
  });
  it('installation.md installs the pack from the published OCI chart (0.2.0)', () => {
    const page = readPage('installation.md');
    expect(page).toMatch(/repoURL:\s*quay\.io\/nebari\/charts\b/);
    expect(page).toMatch(/chart:\s*nebari-llm-serving\b/);
    expect(page).toMatch(/targetRevision:\s*"0\.2\.0"/);
    expect(page).not.toMatch(/path:\s*charts\/nebari-llm-serving\b/);
    expect(page).not.toMatch(/targetRevision:\s*v0\.1\.0-alpha\.9\b/);
  });
});

const CERT_MANAGER_VALUES = {
  controller: { mutatingWebhook: { certManager: { enable: true } } },
};
const TRACING_VALUES = {
  extProc: {
    extraEnvVars: [
      { name: 'OTEL_EXPORTER_OTLP_ENDPOINT', value: 'http://opentelemetry-collector.monitoring.svc.cluster.local:4318' },
      { name: 'AI_GATEWAY_TRACING_SEMCONV', value: 'gen_ai' },
    ],
  },
};
const GATEWAY_VALUES = { ...CERT_MANAGER_VALUES, ...TRACING_VALUES };

// Reads one pin from versions.env at the repository root; fails if it is absent.
const pinFromVersionsEnv = (key) => {
  const text = readFileSync(fileURLToPath(new URL('../../versions.env', import.meta.url)), 'utf8');
  const value = text.match(new RegExp(`^${key}=(.+)$`, 'm'))?.[1];
  if (!value) throw new Error(`${key} missing from versions.env`);
  return value;
};
const loadAllYaml = (text) => yaml.loadAll(text).filter(Boolean);

const fencedYaml = (md) =>
  [...md.matchAll(/```yaml\n([\s\S]*?)```/g)].map((m) => m[1]);

const findApp = (parsed, name) =>
  parsed.find((d) => d?.kind === 'Application' && d?.metadata?.name === name);

const exampleApps = () => loadAllYaml(readExample('ai-gateway-prereqs.yaml'));

// The page carries %%pin:KEY%% tokens that remark-pins fills in at build time, so
// resolve them from versions.env here to read the manifests as readers see them.
const resolvePins = (text) =>
  text.replace(/%%pin:([A-Za-z0-9_]+)%%/g, (_m, key) => pinFromVersionsEnv(key));

const installApps = () =>
  fencedYaml(resolvePins(readPage('installation.md'))).flatMap((block) => {
    try {
      return loadAllYaml(block);
    } catch {
      return [];
    }
  });

describe('AI Gateway webhook TLS is cert-manager backed', () => {
  it('the example enables cert-manager mode on the controller Application', () => {
    const ctrl = findApp(exampleApps(), 'envoy-ai-gateway');
    expect(ctrl).toBeDefined();
    expect(yaml.load(ctrl.spec.source.helm.values)).toEqual(GATEWAY_VALUES);
  });

  it('does not put the values on the CRDs Application', () => {
    const crds = findApp(exampleApps(), 'envoy-ai-gateway-crds');
    expect(crds).toBeDefined();
    expect(crds.spec.source.helm?.values).toBeUndefined();
  });

  it('the installation guide manifest carries byte-identical values', () => {
    const inline = findApp(installApps(), 'envoy-ai-gateway');
    expect(inline).toBeDefined();
    const fromDocs = yaml.load(inline.spec.source.helm.values);
    const fromExample = yaml.load(
      findApp(exampleApps(), 'envoy-ai-gateway').spec.source.helm.values,
    );
    expect(fromDocs).toEqual(fromExample);
    expect(fromDocs).toEqual(GATEWAY_VALUES);
  });

  it('the installation guide shows the three Applications exactly as the file holds them', () => {
    // Section 4.2 is a copy of examples/ai-gateway-prereqs.yaml for readers;
    // the helm values are compared as YAML, the rest field for field.
    const normalized = (app) => {
      const copy = structuredClone(app);
      if (copy.spec.source.helm?.values) copy.spec.source.helm.values = yaml.load(copy.spec.source.helm.values);
      return copy;
    };
    for (const name of ['envoy-ai-gateway-crds', 'gateway-api-inference-extension', 'envoy-ai-gateway']) {
      const inline = findApp(installApps(), name);
      expect(inline, name).toBeDefined();
      expect(normalized(inline)).toEqual(normalized(findApp(exampleApps(), name)));
    }
  });

  it('both pin the same chart version, and that version is AI_GATEWAY_VERSION from versions.env', () => {
    // Bumping the AI Gateway chart is issue #175. Change AI_GATEWAY_VERSION in
    // versions.env, re-run render-pins, update the installation guide, and do a
    // fresh render-determinism run, because a newer chart may reintroduce
    // render-time certificate generation. The guide and the example must agree
    // with each other and with the pin file.
    const a = findApp(exampleApps(), 'envoy-ai-gateway').spec.source.targetRevision;
    const b = findApp(installApps(), 'envoy-ai-gateway').spec.source.targetRevision;
    expect(a).toBe(b);
    expect(a).toBe(pinFromVersionsEnv('AI_GATEWAY_VERSION'));
  });
});

describe('render-determinism script stays in sync with the example', () => {
  const script = () =>
    readFileSync(
      fileURLToPath(new URL('../../scripts/check-render-determinism.sh', import.meta.url)),
      'utf8',
    );

  it('pins the same chart version as the example, read from versions.env', () => {
    expect(script()).toMatch(
      /^CHART_VERSION=\$\(grep -E '\^AI_GATEWAY_VERSION=' "\$ROOT\/versions\.env"/m,
    );
    const inScript = pinFromVersionsEnv('AI_GATEWAY_VERSION');
    const inExample = findApp(exampleApps(), 'envoy-ai-gateway').spec.source.targetRevision;
    expect(inScript).toBe(inExample);
  });

  it('uses the same values as the example', () => {
    const block = script().match(/^VALUES='([\s\S]*?)'$/m)?.[1];
    expect(block).toBeDefined();
    expect(yaml.load(block)).toEqual(CERT_MANAGER_VALUES);
  });
});

describe('installation guide shows the pinned Envoy proxy image', () => {
  // Section 6.4 writes ENVOY_PROXY_IMAGE out in its table and YAML snippet.
  // render-pins keeps the example in step with versions.env but not the guide,
  // so bumping the pin without the guide would leave readers copying an old
  // (possibly unpatched) image.
  it('names only ENVOY_PROXY_IMAGE from versions.env for its Envoy minor line', () => {
    const pin = pinFromVersionsEnv('ENVOY_PROXY_IMAGE');
    const minor = pin.match(/:distroless-v(\d+\.\d+)\./)?.[1];
    expect(minor).toBeDefined();
    const page = readPage('installation.md');
    const sameLine = new RegExp(
      `docker\\.io/envoyproxy/envoy:distroless-v${minor.replace('.', '\\.')}\\.\\d+@sha256:[0-9a-f]{64}`,
      'g',
    );
    for (const ref of page.match(sameLine) ?? []) {
      expect(ref).toBe(pin);
    }
    // The table row and the YAML snippet, written out or as the docs pin token.
    const uses =
      page.split(pin).length - 1 + page.split('%%pin:ENVOY_PROXY_IMAGE%%').length - 1;
    expect(uses).toBeGreaterThanOrEqual(2);
  });
});

describe('AI Gateway tracing', () => {
  const rawValues = () => findApp(exampleApps(), 'envoy-ai-gateway').spec.source.helm.values;

  it('sends no message content and keeps the session header default', () => {
    const v = yaml.load(rawValues());
    const names = (v.extProc?.extraEnvVars ?? []).map((e) => e.name);
    for (const n of [
      'OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT',
      'OTEL_EXPORTER_OTLP_PROTOCOL',
      'OTEL_METRICS_EXPORTER',
    ]) {
      expect(names).not.toContain(n);
    }
    expect(v.controller?.spanRequestHeaderAttributes).toBeUndefined();
  });

  it('says spans need a trace backend', () => {
    const install = readPage('installation.md');
    const section5 = install.slice(install.indexOf('## 5.'), install.indexOf('## 6.'));
    expect(rawValues()).toMatch(/trace backend/i);
    expect(readPage('quickstart.mdx')).toMatch(/trace backend/i);
    expect(section5).toMatch(/trace backend/i);
  });

  it('does not put tracing on the CRDs Application', () => {
    expect(findApp(exampleApps(), 'envoy-ai-gateway-crds').spec.source.helm?.values).toBeUndefined();
  });
});

describe('AI Gateway webhook troubleshooting states the correct root cause', () => {
  const page = () => readPage('troubleshooting.md');

  it('does not blame startup CA generation or pod rescheduling', () => {
    const text = page();
    expect(text).not.toMatch(/controller\s+generates/i);
    expect(text).not.toMatch(/generates?\s+a\s+new\s+CA/i);
    expect(text).not.toMatch(/new\s+pod\s+generates/i);
  });

  it('names render-time generation as the cause', () => {
    expect(page()).toMatch(/render[-\s]time/i);
  });

  it('points at cert-manager mode as the remedy', () => {
    expect(page()).toMatch(/certManager|cert-manager mode/);
  });

  it('never labels rollout restart as the fix', () => {
    expect(page()).not.toMatch(
      /\*\*Fix:[\s\S]{0,300}?rollout restart deploy -n envoy-ai-gateway-system/,
    );
  });

  it('documents the dry-run admission probe', () => {
    const text = page();
    expect(text).toMatch(/--dry-run=server/);
    expect(text).toMatch(/app\.kubernetes\.io\/managed-by:\s*envoy-gateway/);
  });

  it('every probe carries the gateway owner labels the mutator needs to inject', () => {
    // AI Gateway v1.1.0 injects ai-gateway-extproc only into pods labelled with
    // the owning Gateway, as real Envoy proxy pods are. Without these two
    // labels the probe is admitted but never shows the sidecar.
    const probes = page().split('generateName: aigw-webhook-probe-').slice(1)
      .map((rest) => rest.split('spec:')[0]);
    expect(probes.length).toBeGreaterThan(0);
    for (const labels of probes) {
      expect(labels).toMatch(/gateway\.envoyproxy\.io\/owning-gateway-name:\s*nebari-gateway/);
      expect(labels).toMatch(/gateway\.envoyproxy\.io\/owning-gateway-namespace:\s*envoy-gateway-system/);
    }
  });

  it('carries the measured rotation window', () => {
    expect(page()).toMatch(/43 and 56 seconds/);
  });
});

describe('AI Gateway webhook installation runbook states the correct root cause', () => {
  const page = () => readPage('installation.md');

  it('does not blame startup CA generation or pod rescheduling', () => {
    const text = page();
    expect(text).not.toMatch(/controller\s+generates/i);
    expect(text).not.toMatch(/generates?\s+a\s+new\s+CA/i);
    expect(text).not.toMatch(/new\s+pod\s+generates/i);
  });

  it('names render-time generation as the cause', () => {
    expect(page()).toMatch(/render[-\s]time/i);
  });

  it('points at cert-manager mode as the remedy', () => {
    expect(page()).toMatch(/cert-manager mode/);
  });

  it('never labels rollout restart as the fix', () => {
    expect(page()).not.toMatch(
      /\*\*Fix:[\s\S]{0,300}?rollout restart deploy -n envoy-ai-gateway-system/,
    );
  });

  it('does not publish the unsafe rollout-restart workaround', () => {
    // Section 12.2 defers to troubleshooting.md for emergency repair, so this
    // command form must not appear on this page at all. The `deploy/NAME -n NS`
    // form used by the unrelated PostRouteModify crashloop fix is a different
    // remedy for a different bug and is deliberately not matched here.
    expect(page()).not.toMatch(/rollout restart deploy -n envoy-ai-gateway-system/);
  });

  it('documents the dry-run admission probe', () => {
    const text = page();
    expect(text).toMatch(/--dry-run=server/);
    expect(text).toMatch(/app\.kubernetes\.io\/managed-by:\s*envoy-gateway/);
  });

  it('every probe carries the gateway owner labels the mutator needs to inject', () => {
    // AI Gateway v1.1.0 injects ai-gateway-extproc only into pods labelled with
    // the owning Gateway, as real Envoy proxy pods are. Without these two
    // labels the probe is admitted but never shows the sidecar.
    const probes = page().split('generateName: aigw-webhook-probe-').slice(1)
      .map((rest) => rest.split('spec:')[0]);
    expect(probes.length).toBeGreaterThan(0);
    for (const labels of probes) {
      expect(labels).toMatch(/gateway\.envoyproxy\.io\/owning-gateway-name:\s*nebari-gateway/);
      expect(labels).toMatch(/gateway\.envoyproxy\.io\/owning-gateway-namespace:\s*envoy-gateway-system/);
    }
  });

  it('documents the cainjector prerequisite', () => {
    expect(page()).toMatch(/cainjector/);
  });
});

describe('installation guide section 8.1 pack Application', () => {
  // The chart refuses to render without frontend.keycloak.url while
  // frontend.enabled is true (its default), in every released version.
  const block = () => {
    const page = readPage('installation.md');
    const section = page.slice(page.indexOf('### 8.1'), page.indexOf('### 8.2'));
    const fence = section.match(/```yaml\n([\s\S]*?)```/);
    expect(fence).not.toBeNull();
    return fence[1];
  };

  it('sets frontend.keycloak.url', () => {
    expect(block()).toMatch(/\n\s+frontend:\n\s+keycloak:\n\s+url:\s*"https:\/\/keycloak\.<baseDomain>"/);
  });
});

describe('tracing page', () => {
  const pagePath = new URL('../src/content/docs/tracing.mdx', import.meta.url);

  it('exists and embeds the AI Gateway example through ExampleCode', () => {
    expect(existsSync(pagePath)).toBe(true);
    const page = readPage('tracing.mdx');
    expect(page).toContain("import Code from '../../components/ExampleCode.astro'");
    expect(page).toContain("import gatewayExample from '../../../../examples/ai-gateway-prereqs.yaml?raw'");
    expect(page).toContain('<Code code={gatewayExample} lang="yaml" title="examples/ai-gateway-prereqs.yaml" />');
  });

  it('covers the settings, backend, sessions, sampling and content opt-in', () => {
    const page = readPage('tracing.mdx');
    for (const re of [
      /AI_GATEWAY_TRACING_SEMCONV/,
      /trace backend/i,
      /agent-session-id/,
      /session\.id/,
      /parent-based/i,
      /OTEL_TRACES_SAMPLER/,
      /OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT/,
    ]) {
      expect(page).toMatch(re);
    }
  });

  it('does not set the message content variable', () => {
    const page = readPage('tracing.mdx');
    expect(page).not.toMatch(/OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT\s*[:=]/);
  });

  it('is in the sidebar', () => {
    const config = readFileSync(new URL('../astro.config.mjs', import.meta.url), 'utf8');
    expect(config).toContain("slug: 'tracing'");
  });
});
