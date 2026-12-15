# moov-io/ach HTTP server, built from the release tag with Antithesis instrumentation.
FROM golang:1-trixie AS build
ARG ACH_VERSION=v1.71.2
ARG SDK_VERSION=v0.9.0
RUN go install github.com/antithesishq/antithesis-sdk-go/tools/antithesis-go-toolexec@${SDK_VERSION}
RUN git clone --depth 1 --branch ${ACH_VERSION} https://github.com/moov-io/ach.git /src
WORKDIR /src
# The instrumentor adds calls to the SDK, so the module must require it.
RUN go get github.com/antithesishq/antithesis-sdk-go@${SDK_VERSION}
ENV CGO_ENABLED=1
RUN mkdir -p /out /symbols && \
    go build -toolexec=antithesis-go-toolexec -o /out/server ./cmd/server && \
    test "$(go tool nm /out/server | grep -c 'voidstarHandler).init_coverage')" -gt 0

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends curl jq ca-certificates procps && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/server /usr/local/bin/ach-server
COPY --from=build /symbols /symbols
EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/ach-server"]
