# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN test -n "$TARGETARCH" \
 && if [ "$TARGETARCH" = "arm" ]; then \
      export GOARM="${TARGETVARIANT#v}"; \
    fi \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags="-s -w" \
    -o /out/ygg-picker ./cmd/ygg-picker

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
 && mkdir -p /var/lib/ygg-picker
COPY --from=build /out/ygg-picker /usr/local/bin/ygg-picker
USER root
VOLUME ["/var/lib/ygg-picker"]
ENTRYPOINT ["/usr/local/bin/ygg-picker"]
CMD ["-config", "/etc/ygg-picker/config.json", "run"]
