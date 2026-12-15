FROM golang:1-trixie AS build
ARG SDK_VERSION=v0.9.0
RUN go install github.com/antithesishq/antithesis-sdk-go/tools/antithesis-go-toolexec@${SDK_VERSION}
WORKDIR /src
COPY driver/go.mod driver/go.sum ./
RUN go mod download
COPY driver/*.go ./
ENV CGO_ENABLED=1
# Instrument the driver and the ach library it runs in-process.
ENV ANTITHESIS_INSTRUMENT=achdriver,github.com/moov-io/ach
RUN mkdir -p /out /symbols && \
    go build -toolexec=antithesis-go-toolexec -o /out/driver . && \
    test "$(go tool nm /out/driver | grep -c 'voidstarHandler).init_coverage')" -gt 0

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends curl jq ca-certificates procps && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/driver /usr/local/bin/driver
COPY --from=build /symbols /symbols
COPY driver/first_start_workload driver/serial_driver_wait /opt/antithesis/test/v1/main/
RUN chmod 755 /opt/antithesis/test/v1/main/*
CMD ["/usr/local/bin/driver"]
