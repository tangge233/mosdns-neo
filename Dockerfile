FROM golang:latest as builder
ARG CGO_ENABLED=0

COPY ./ /root/src/
WORKDIR /root/src/
RUN go build -ldflags "-s -w -X main.version=$(git describe --tags --long --always)" -trimpath -o mosdns-neo

FROM alpine:latest

COPY --from=builder /root/src/mosdns-neo /usr/bin/

RUN apk add --no-cache ca-certificates