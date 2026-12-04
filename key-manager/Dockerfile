# Build context must be the repository root so the modules it uses are available.
# Usage: docker build -f key-manager/Dockerfile -t key-manager:dev .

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

USER 65532:65532

ENTRYPOINT ["/key-manager"]
