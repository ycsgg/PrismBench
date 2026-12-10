# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && \
    arch="$(dpkg --print-architecture)" && \
    cross_pkg="" && \
    if [ "$arch" != "amd64" ]; then cross_pkg="binutils-x86-64-linux-gnu"; fi && \
    if [ "$arch" != "arm64" ]; then cross_pkg="$cross_pkg binutils-aarch64-linux-gnu"; fi && \
    apt-get install -y --no-install-recommends \
      gdb gcc libc6-dev binutils $cross_pkg file ca-certificates bash && \
    rm -rf /var/lib/apt/lists/* && \
    mv /usr/bin/gdb /usr/bin/gdb.real && \
    printf '#!/bin/sh\nexec env -u PYTHONHOME -u PYTHONPATH -u LD_LIBRARY_PATH /usr/bin/gdb.real "$@"\n' > /usr/bin/gdb && \
    chmod +x /usr/bin/gdb
