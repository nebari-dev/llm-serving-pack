# openmeter-api: the usage API, answered from OpenMeter. The pages that show
# it are in the pack's web app (frontend/).
#
# Build from the repository root, which holds the shared module too:
#   docker build -f usage-console/Dockerfile -t usage-console .

FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS api
WORKDIR /src
COPY shared/ shared/
COPY usage-console/server/go.mod usage-console/server/go.sum usage-console/server/
WORKDIR /src/usage-console/server
RUN go mod download
COPY usage-console/server/ ./
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/buildinfo.Version=${VERSION}" -o /openmeter-api ./cmd/openmeter-api

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=api /openmeter-api /openmeter-api
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/openmeter-api", "-addr", ":8080"]
