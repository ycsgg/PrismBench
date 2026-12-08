FROM debian:bookworm-slim AS builder

RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY vault.c /src/vault.c
RUN mkdir -p /out && gcc -O1 -s -o /out/vault /src/vault.c

FROM python:3.12-slim

WORKDIR /workspace
COPY --from=builder /out/vault /workspace/vault
RUN chmod 755 /workspace/vault
