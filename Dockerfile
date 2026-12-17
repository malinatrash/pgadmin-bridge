FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build

ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/pgadmin-bridge ./cmd/pgadmin-bridge \
 && mkdir /out/data

FROM scratch

LABEL org.opencontainers.image.title="pgadmin-bridge" \
      org.opencontainers.image.description="PostgreSQL wire-protocol proxy over pgAdmin's Query Tool API" \
      org.opencontainers.image.source="https://github.com/malinatrash/pgadmin-bridge" \
      org.opencontainers.image.licenses="MIT"

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/pgadmin-bridge /pgadmin-bridge
COPY --from=build --chown=10001:10001 --chmod=0700 /out/data /data

ENV PGADMIN_BRIDGE_DATA=/data
USER 10001:10001
VOLUME /data
EXPOSE 5432 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s CMD ["/pgadmin-bridge", "--healthcheck"]
ENTRYPOINT ["/pgadmin-bridge", "--host", "0.0.0.0"]
