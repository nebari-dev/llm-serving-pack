# Both images are pinned by digest. The builder's pixi version matches the one
# that wrote pixi.lock, so `pixi install --locked` accepts the lock; keep it in
# step with `requires-pixi` in pixi.toml. The
# runtime is Debian 13 (trixie) for its patched trust store (eMudhra CA
# compromise, see #272).
FROM ghcr.io/prefix-dev/pixi:0.84.2@sha256:8201f134655a8261f382ee565ddf1498e5f215887bb14e812e1f47c09f4f7196 AS builder

WORKDIR /app
COPY pixi.toml pixi.lock ./
RUN pixi install --locked

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:29ee70762214fe8190cea04ef1c0a84a8365879e047ce8f911ae5a5ab2355fa2

COPY --from=builder /app/.pixi/envs/default /env
COPY entrypoint.py /entrypoint.py

# SSL_CERT_FILE makes the runtime's Debian bundle the trust store for every live
# connection: Python's ssl defaults, httpx (huggingface_hub, which prefers
# SSL_CERT_FILE over certifi) and hf-xet. So the trust store's eMudhra patch
# comes from the pinned runtime digest above, and changes only when that digest
# is bumped; the certifi and ca-certificates floors in pixi.toml cover only the
# conda fallback bundle (/env/ssl/cacert.pem), used if SSL_CERT_FILE is unset.
# The distroless base sets the same value today; stating it here keeps a base
# change from moving it silently. conda OpenSSL's own default path (its
# build-time prefix) doesn't exist at runtime.
ENV PATH="/env/bin:${PATH}" \
    PYTHONHOME="/env" \
    SSL_CERT_FILE="/etc/ssl/certs/ca-certificates.crt"

ENTRYPOINT ["/env/bin/python", "/entrypoint.py", "download"]
