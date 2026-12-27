FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY . .
RUN go test ./... && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /plugkeeper . && \
    mkdir /rootfs-data

FROM scratch
LABEL org.opencontainers.image.title="Plugkeeper" org.opencontainers.image.source="https://github.com/L480/plugkeeper"
COPY --from=build /plugkeeper /plugkeeper
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=8887:8887 /rootfs-data /data
USER 8887:8887
ENV DATA_DIR=/data
EXPOSE 8080 8887
HEALTHCHECK --interval=30s --timeout=5s CMD ["/plugkeeper", "-healthcheck"]
ENTRYPOINT ["/plugkeeper"]
