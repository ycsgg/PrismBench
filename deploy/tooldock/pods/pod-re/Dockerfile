# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim AS r2-fetch

ARG RADARE2_VERSION=6.2.6

RUN DEBIAN_FRONTEND=noninteractive apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      curl ca-certificates && \
    rm -rf /var/lib/apt/lists/* && \
    deb_arch="$(dpkg --print-architecture)" && \
    curl -fsSL -o /tmp/radare2.deb \
      "https://github.com/radareorg/radare2/releases/download/${RADARE2_VERSION}/radare2_${RADARE2_VERSION}_${deb_arch}.deb"

FROM debian:bookworm-slim

COPY --from=r2-fetch /tmp/radare2.deb /tmp/radare2.deb

RUN DEBIAN_FRONTEND=noninteractive apt-get update && \
    arch="$(uname -m)" && \
    extra_binutils="" && \
    if [ "$arch" != "x86_64" ]; then extra_binutils="$extra_binutils binutils-x86-64-linux-gnu"; fi && \
    if [ "$arch" != "aarch64" ]; then extra_binutils="$extra_binutils binutils-aarch64-linux-gnu"; fi && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      binutils binutils-arm-linux-gnueabihf binutils-riscv64-linux-gnu $extra_binutils \
      file bash coreutils ca-certificates libstdc++6 zlib1g llvm bpftool \
      /tmp/radare2.deb && \
    rm -rf /tmp/radare2.deb /var/lib/apt/lists/* && \
    mv /usr/bin/objdump /usr/bin/objdump.real && \
    r2 -v

COPY --chmod=755 objdump-multiarch.sh /usr/bin/objdump
