# openmeter-setup: the openmeter subchart's setup Jobs (bootstrap features and
# prices, make the ClickHouse password Secret once).
#
# Build from the repository root, which holds the shared module too:
#   docker build -f openmeter-setup/Dockerfile -t openmeter-setup .

FROM golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build
WORKDIR /src
COPY shared/ shared/
COPY openmeter-setup/go.mod openmeter-setup/
COPY openmeter-setup/cmd/ openmeter-setup/cmd/
COPY openmeter-setup/internal/ openmeter-setup/internal/
WORKDIR /src/openmeter-setup
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /openmeter-setup ./cmd/openmeter-setup

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /openmeter-setup /openmeter-setup
USER 65532:65532
ENTRYPOINT ["/openmeter-setup"]
