# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN test -n "$TARGETARCH" \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags="-s -w" \
    -o /out/ygg-picker ./cmd/ygg-picker

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
 && addgroup -S -g 10001 picker \
 && adduser -S -u 10001 -G picker -H -h /var/lib/ygg-picker picker \
 && mkdir -p /var/lib/ygg-picker \
 && chown -R picker:picker /var/lib/ygg-picker
COPY --from=build /out/ygg-picker /usr/local/bin/ygg-picker
USER 10001:10001
VOLUME ["/var/lib/ygg-picker"]
ENTRYPOINT ["/usr/local/bin/ygg-picker"]
CMD ["-config", "/etc/ygg-picker/config.json", "run"]
