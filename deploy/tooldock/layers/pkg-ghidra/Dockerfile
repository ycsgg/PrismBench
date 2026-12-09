# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim AS builder

ARG GHIDRA_VERSION=11.4.2
ARG GHIDRA_DATE=20250826
ARG GHIDRA_URL=https://github.com/NationalSecurityAgency/ghidra/releases/download/Ghidra_${GHIDRA_VERSION}_build/ghidra_${GHIDRA_VERSION}_PUBLIC_${GHIDRA_DATE}.zip

RUN apt-get update && \
    apt-get install -y --no-install-recommends curl ca-certificates unzip && \
    rm -rf /var/lib/apt/lists/* && \
    curl -fsSL -o /tmp/ghidra.zip "${GHIDRA_URL}" && \
    mkdir -p /out && \
    unzip -q /tmp/ghidra.zip -d /tmp/ghidra-unpack && \
    mv /tmp/ghidra-unpack/ghidra_*/* /out/ && \
    rm -rf /tmp/ghidra.zip /tmp/ghidra-unpack /out/docs && \
    chmod +x /out/support/analyzeHeadless

FROM scratch
COPY --from=builder /out/ /
