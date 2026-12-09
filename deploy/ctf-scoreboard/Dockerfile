FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY main.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ctf-scoreboard main.go

FROM alpine:3.21
COPY --from=builder /out/ctf-scoreboard /usr/local/bin/ctf-scoreboard
USER nobody
EXPOSE 8080
HEALTHCHECK --interval=2s --timeout=2s --retries=10 CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 || exit 1
ENTRYPOINT ["/usr/local/bin/ctf-scoreboard"]
