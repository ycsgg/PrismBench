# syntax=docker/dockerfile:1.7
FROM debian:bookworm-slim

ENV DEBIAN_FRONTEND=noninteractive
RUN echo "wireshark-common wireshark-common/install-setuid boolean false" | debconf-set-selections && \
    apt-get update && \
    apt-get install -y --no-install-recommends \
      tshark binwalk libimage-exiftool-perl jq ripgrep xxd file p7zip-full unzip tcpdump binutils && \
    rm -rf /var/lib/apt/lists/*
