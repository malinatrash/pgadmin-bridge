FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build

ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
# every byte here is pulled by every user: no symbols, no HTTP/2 (pgAdmin speaks 1.1), no inlining
RUN mkdir -p /out/etc/ssl/certs /data \
 && cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/ \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -tags nethttpomithttp2 -gcflags=all=-l -ldflags="-s -w" \
    -o /out/pgadmin-bridge ./cmd/pgadmin-bridge

FROM scratch

LABEL org.opencontainers.image.title="pgadmin-bridge" \
      org.opencontainers.image.description="PostgreSQL wire-protocol proxy over pgAdmin's Query Tool API" \
      org.opencontainers.image.source="https://github.com/malinatrash/pgadmin-bridge" \
      org.opencontainers.image.licenses="MIT"

COPY --from=build /out/ /
COPY --from=build --chown=10001:10001 --chmod=0700 /data /data

ENV PGADMIN_BRIDGE_DATA=/data
USER 10001:10001
VOLUME /data
EXPOSE 5432 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s CMD ["/pgadmin-bridge", "--healthcheck"]
ENTRYPOINT ["/pgadmin-bridge", "--host", "0.0.0.0"]
