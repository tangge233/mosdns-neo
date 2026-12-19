FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
ARG VERSION=dev/unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eu; \
    if [ "$TARGETARCH" = "arm" ]; then export GOARM="${TARGETVARIANT#v}"; fi; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
      go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /src/mosdns-neo .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates && mkdir -p /etc/mosdns
COPY --from=build /src/mosdns-neo /usr/bin/mosdns-neo
VOLUME ["/etc/mosdns"]
EXPOSE 53/udp 53/tcp
ENTRYPOINT ["/usr/bin/mosdns-neo"]
CMD ["start", "--dir", "/etc/mosdns"]
