# syntax=docker/dockerfile:1.7
FROM alpine:3.21

RUN apk add --no-cache \
      radare2 binutils binutils-armv7 binutils-riscv64 \
      file bash coreutils ca-certificates libstdc++ zlib gcompat && \
    arch="$(uname -m)" && \
    if [ "$arch" != "x86_64" ]; then apk add --no-cache binutils-x86_64; fi && \
    if [ "$arch" != "aarch64" ]; then apk add --no-cache binutils-aarch64; fi && \
    mv /usr/bin/objdump /usr/bin/objdump.real && \
    r2 -v

COPY objdump-multiarch.sh /usr/bin/objdump
RUN chmod 755 /usr/bin/objdump
