# syntax=docker/dockerfile:1.7
FROM alpine:3.21

RUN apk add --no-cache \
      radare2 binutils file bash coreutils ca-certificates libstdc++ zlib gcompat && \
    r2 -v
