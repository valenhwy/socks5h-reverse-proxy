FROM golang:1.22-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates git
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/socks5h-reverse-proxy ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app app
WORKDIR /app
COPY --from=build /out/socks5h-reverse-proxy /app/socks5h-reverse-proxy
USER app
ENV CONFIG_PATH=/app/config.json
EXPOSE 8080 9001 9002
HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD ["/app/socks5h-reverse-proxy", "-healthcheck", "http://127.0.0.1:18000/healthz"]
ENTRYPOINT ["/app/socks5h-reverse-proxy"]
