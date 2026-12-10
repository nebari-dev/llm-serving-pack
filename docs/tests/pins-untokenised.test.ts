import { describe, it, expect } from 'vitest';
import { readFileSync, readdirSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parsePins } from '../src/plugins/remark-pins';

const docsDir = fileURLToPath(new URL('..', import.meta.url));
const contentDir = join(docsDir, 'src/content/docs');
const pins = parsePins(readFileSync(join(docsDir, '..', 'versions.env'), 'utf8'));

// Lines that keep a pin value on purpose. Identified by a stable substring of
// the line, not a line number, so edits elsewhere in the file do not break this.
//  - upgrading.mdx: the historical AI Gateway 0.5 procedure and the upstream
//    permalink are frozen at the release they describe.
//  - Measurements and observed behaviour name the version they were seen on.
//    A pin bump must not move the claim onto a version nobody measured; re-run
//    the measurement and update the literal instead.
//  - installation.md: the upstream values permalink names the release the
//    values were copied from.
//  - The eMudhra notes (#272) name the Envoy Gateway releases whose built-in
//    proxy image is unpatched. That stays true of those releases after a pin
//    bump.
const ALLOW: Array<{ file: string; contains: string }> = [
  { file: 'installation.md', contains: 'The built-in images of Envoy Gateway v1.8.1 (`envoy:distroless-v1.38.1`)' },
  { file: 'installation.md', contains: 'and v1.9.1 (`envoy:distroless-v1.39.1`, which NIC v0.15 to v0.19' },
  { file: 'troubleshooting.md', contains: "Envoy Gateway's built-in image (`envoy:distroless-v1.38.1` on Envoy Gateway 1.8.1)" },
  { file: 'upgrading.mdx', contains: 'The Envoy proxy images that Envoy Gateway 1.8.1 and 1.9.1 (the version NIC' },
  { file: 'upgrading.mdx', contains: 'ai-gateway/blob/v1.1.0/RELEASES.md' },
  { file: 'upgrading.mdx', contains: 'ai-gateway/blob/v1.1.0/internal/controller/gateway.go' },
  { file: 'troubleshooting.md', contains: 'Measured at **43 and 56 seconds** on AI Gateway v1.1.0' },
  { file: 'troubleshooting.md', contains: 'With Envoy Gateway v1.8.1, malformed PEM can pass' },
  { file: 'installation.md', contains: 'Measured on AI Gateway v1.1.0:' },
  { file: 'installation.md', contains: '(3 seconds measured on AI Gateway v1.1.0)' },
  { file: 'installation.md', contains: 'ai-gateway/blob/v1.1.0/manifests/envoy-gateway-values.yaml' },
];

function walk(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? walk(join(dir, e.name)) : /\.mdx?$/.test(e.name) ? [join(dir, e.name)] : [],
  );
}

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

// The tag of a digest-pinned image value: "repo:tag@sha256:..." gives "tag",
// and a bare "tag@sha256:..." (CNPG_IMAGE_TAG) gives "tag". Docs often quote
// the tag alone, so it must count as the pin too.
const imageTag = (value: string): string | undefined => {
  const at = value.indexOf('@');
  if (at < 0) return undefined;
  const ref = value.slice(0, at);
  const colon = ref.lastIndexOf(':');
  if (colon > ref.lastIndexOf('/')) return ref.slice(colon + 1);
  return ref.includes('/') ? undefined : ref; // repo@digest has no tag
};

// Each pin value and the tag of each image pin, plus the v-less form of any
// v-prefixed one (chart versions and prose such as "Envoy Gateway 1.8.1").
// Digit boundaries stop 1.5.1 matching inside 11.5.10 or 1.5.1.2.
const needles = Object.entries(pins).flatMap(([key, value]) => {
  const tag = imageTag(value);
  const bases = tag ? [value, tag] : [value];
  const forms = bases.flatMap((b) => (b.startsWith('v') ? [b, b.slice(1)] : [b]));
  return forms.map((f) => ({ key, text: f, re: new RegExp(`(?<![\\d.])${escapeRe(f)}(?!\\d|\\.\\d)`) }));
});

describe('docs pins', () => {
  it('no untokenised pin values', () => {
    const hits: string[] = [];
    for (const file of walk(contentDir)) {
      const rel = relative(contentDir, file);
      readFileSync(file, 'utf8').split('\n').forEach((line, i) => {
        if (ALLOW.some((a) => a.file === rel && line.includes(a.contains))) return;
        const seen = new Set<string>();
        for (const n of needles) {
          if (seen.has(n.key) || !n.re.test(line)) continue;
          seen.add(n.key);
          hits.push(`${rel}:${i + 1}: ${n.text} (use %%pin:${n.key}%%)`);
        }
      });
    }
    expect(hits, `pin values written as literals:\n${hits.join('\n')}`).toEqual([]);
  });
});
