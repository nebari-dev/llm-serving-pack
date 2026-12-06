# Sourced by integration-up.sh and tracing-resilience.sh: the one place the
# kind-dev tracing collector (manifests/tracing-collector.yaml) is applied.
# Needs KUBECTL (kubectl pinned to the kind context) and the cwd set to dev/.
#
# A pod template annotation holds the manifest's hash, so a changed collector
# config rolls the pod and an unchanged one rolls nothing. Callers wait for the
# rollout themselves.
apply_tracing_collector() {
  yq "(select(.kind == \"Deployment\") | .spec.template.metadata.annotations.\"dev/manifest-sha256\") = \"$(sha256sum manifests/tracing-collector.yaml | cut -d' ' -f1)\"" \
    manifests/tracing-collector.yaml | $KUBECTL apply -f - >/dev/null
}
