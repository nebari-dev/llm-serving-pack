#!/usr/bin/env bash
# The legs of the "integration" job in .github/workflows/journeys.yaml together
# run every integration-tier feature of tests/journeys/features.toml, each once.
#
#   bash scripts/tests/test-journeys-legs.sh
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

python3 - "$root" <<'PY'
import sys, tomllib, re
root = sys.argv[1]
tier = {k for k, v in tomllib.load(open(f"{root}/tests/journeys/features.toml", "rb")).items()
        if isinstance(v, dict) and "integration" in v.get("tiers", [])}
text = open(f"{root}/.github/workflows/journeys.yaml").read()
legs = re.findall(r"^\s+features: (F[0-9,F]+)\s*$", text, re.M)
listed = [f for leg in legs for f in leg.split(",")]
problems = []
if not legs:
    problems.append("no matrix leg lists features")
for f in sorted(tier - set(listed)):
    problems.append(f"{f} is an integration-tier feature no leg runs")
for f in sorted(set(listed) - tier):
    problems.append(f"{f} is listed but is not in the integration tier")
for f in sorted({f for f in listed if listed.count(f) > 1}):
    problems.append(f"{f} is run by more than one leg")
if problems:
    print("FAIL " + "; ".join(problems), file=sys.stderr)
    sys.exit(1)
print("ok   the legs run each integration-tier feature once:", ",".join(listed))
PY
