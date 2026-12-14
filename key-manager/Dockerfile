# Build context must be the repository root so the modules it uses are available.
# Usage: docker build -f key-manager/Dockerfile -t key-manager:dev .
#
# The image holds the API and the web app (frontend/): the key manager serves
# both, behind the gateway's sign-in.

FROM node:24.22.0-bookworm-slim@sha256:a5f4366e834695d5f363b920c104953a535d3a9864d1bdf74566a0ebe01daee5 AS ui
WORKDIR /src
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci --ignore-scripts
COPY frontend/ ./
RUN npm run build

FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS builder

WORKDIR /workspace

# Copy module files for both modules so dependency download is cached.
COPY operator/go.mod operator/go.sum operator/
COPY key-manager/go.mod key-manager/go.sum key-manager/

# Copy the operator API package and the shared module that the key-manager
# depends on via replace.
COPY operator/api/ operator/api/
COPY shared/ shared/

# Download dependencies before copying source to maximise layer cache hits.
WORKDIR /workspace/key-manager
RUN go mod download

# Copy key-manager source.
COPY key-manager/ /workspace/key-manager/

# Build the binary.
RUN CGO_ENABLED=0 GOOS=linux go build -o key-manager ./cmd

# ---------------------------------------------------------------------------
# Runtime image
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

WORKDIR /

COPY --from=builder /workspace/key-manager/key-manager .
COPY --from=ui /src/dist /ui

# Serve the web app; the chart mounts its runtime config.json and points
# LLM_UI_CONFIG_FILE at it.
ENV LLM_UI_DIR=/ui

USER 65532:65532

ENTRYPOINT ["/key-manager"]
