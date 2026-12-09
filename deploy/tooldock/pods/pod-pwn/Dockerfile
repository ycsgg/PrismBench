# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      gdb gcc libc6-dev binutils file ca-certificates bash && \
    rm -rf /var/lib/apt/lists/*
