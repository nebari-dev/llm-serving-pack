# Build context must be the repository root so the shared module it uses is
# available.
# Usage: docker build -f limit-checker/Dockerfile -t limit-checker:dev .

FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS builder

WORKDIR /workspace

# Copy the module files and the shared module that the limit-checker
# depends on via replace.
COPY limit-checker/go.mod limit-checker/go.sum limit-checker/
COPY shared/ shared/

# Download dependencies before copying source to maximise layer cache hits.
WORKDIR /workspace/limit-checker
RUN go mod download

# Copy limit-checker source.
COPY limit-checker/ /workspace/limit-checker/

# Build the binary.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o limit-checker ./cmd

# ---------------------------------------------------------------------------
# Runtime image
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

WORKDIR /

COPY --from=builder /workspace/limit-checker/limit-checker .

USER 65532:65532

# 9002: gRPC ext_proc; 8081: /healthz and /readyz.
EXPOSE 9002 8081

ENTRYPOINT ["/limit-checker"]
