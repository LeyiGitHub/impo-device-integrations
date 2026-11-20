ARG GO_VERSION=1.26.4

FROM golang:${GO_VERSION}-alpine AS build

ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=$GOPROXY

RUN apk add --no-cache build-base opus-dev pkgconf

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=1 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/device-gateway ./cmd/device-gateway

FROM alpine:3.22

RUN apk add --no-cache ca-certificates opus tzdata \
    && addgroup -S app \
    && adduser -S -G app app

WORKDIR /app

COPY --from=build /out/device-gateway /usr/local/bin/device-gateway

ENV DEVICE_GATEWAY_ADDR=0.0.0.0:18080
ENV PATH=/usr/local/bin:/opt/device-gateway/bin:$PATH

EXPOSE 18080

USER app

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -qO- http://127.0.0.1:18080/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/device-gateway"]
