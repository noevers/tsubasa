# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

FROM golang:1.27.3-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/tsubasa-tun ./cmd/tsubasa-tun

FROM alpine:3.22
RUN apk add --no-cache ca-certificates iproute2 iptables \
    && addgroup -S tsubasa \
    && adduser -S -D -H -G tsubasa tsubasa
COPY --from=build /out/tsubasa-tun /usr/local/bin/tsubasa-tun
EXPOSE 15300/udp
ENTRYPOINT ["/usr/local/bin/tsubasa-tun"]
