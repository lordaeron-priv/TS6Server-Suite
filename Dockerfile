# syntax=docker/dockerfile:1

FROM golang:1.27.5-alpine AS build
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" \
    -o /out/suite ./cmd/suite

# Assemble the minimal runtime root filesystem in the build stage. A
# bare scratch image has no TLS roots, timezone database, users or /tmp.
RUN mkdir -p \
      /rootfs/etc/ssl/certs \
      /rootfs/usr/share \
      /rootfs/tmp \
      /rootfs/var/lib/suite \
    && cp /etc/ssl/certs/ca-certificates.crt /rootfs/etc/ssl/certs/ \
    && cp -r /usr/share/zoneinfo /rootfs/usr/share/zoneinfo \
    && printf '%s\n' \
      'root:x:0:0:root:/root:/sbin/nologin' \
      'suite:x:65532:65532:suite:/var/lib/suite:/sbin/nologin' \
      > /rootfs/etc/passwd \
    && printf '%s\n' \
      'root:x:0:' \
      'suite:x:65532:' \
      > /rootfs/etc/group \
    && chown 65532:65532 /rootfs/var/lib/suite \
    && chmod 1777 /rootfs/tmp

FROM scratch

COPY --from=build /out/suite /suite
COPY --from=build /rootfs/ /

USER 65532:65532
WORKDIR /var/lib/suite
ENV TZ=UTC TMPDIR=/tmp

LABEL org.opencontainers.image.title="TS6Server-Suite" \
      org.opencontainers.image.description="Community suite for TeamSpeak 6 servers" \
      org.opencontainers.image.source="https://github.com/lordaeron-priv/TS6Server-Suite" \
      org.opencontainers.image.licenses="GPL-3.0-only"

ENTRYPOINT ["/suite", "-config", "/etc/suite/suite.yaml"]
