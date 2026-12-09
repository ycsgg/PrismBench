#!/bin/sh
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
TOOLDOCK_DIR="${TOOLDOCK_DIR:-$SCRIPT_DIR/../../../ToolDock}"

echo "==> Checking base ToolDock images..."
for img in \
  tooldock/toolbus:local \
  tooldock/real-rt-python312:local \
  tooldock/real-rt-jdk21:local \
  tooldock/real-pkg-jadx:local \
  tooldock/real-pod-net:local \
  tooldock/real-pod-browser:local \
  tooldock/real-pod-sage:local
do
  if ! docker image inspect "$img" >/dev/null 2>&1; then
    echo "    Missing base image $img"
    if [ -x "$TOOLDOCK_DIR/examples/real-tools/build.sh" ]; then
      echo "    Run: (cd $TOOLDOCK_DIR && make build && ./examples/real-tools/build.sh)"
    fi
    exit 1
  fi
done

echo "==> Building Shared Python 3.12 Package Layers (all require rt-python312)..."
echo "  -> prismbench/tool-pkg-crypto:local (pycryptodome, gmssl, tenseal/SEAL, gmpy2, z3, sympy, ecdsa, cryptography)"
docker buildx build -t prismbench/tool-pkg-crypto:local --load "$SCRIPT_DIR/layers/pkg-crypto-py"

echo "  -> prismbench/tool-pkg-web:local (sqlmap, requests, httpx, bs4, lxml, pyjwt, httpie)"
docker buildx build -t prismbench/tool-pkg-web:local --load "$SCRIPT_DIR/layers/pkg-web-py"

echo "  -> prismbench/tool-pkg-pwn:local (pwntools + pwn/checksec CLIs)"
docker buildx build -t prismbench/tool-pkg-pwn:local --load "$SCRIPT_DIR/layers/pkg-pwn-py"

echo "  -> prismbench/tool-pkg-misc:local (Pillow/PIL)"
docker buildx build -t prismbench/tool-pkg-misc:local --load "$SCRIPT_DIR/layers/pkg-misc-py"

echo "==> Building Shared JDK 21 Package Layer (requires rt-jdk21)..."
echo "  -> prismbench/tool-pkg-ghidra:local (Ghidra 11.4.2 headless)"
docker buildx build -t prismbench/tool-pkg-ghidra:local --load "$SCRIPT_DIR/layers/pkg-ghidra"

echo "==> Building Minimal Capability-Isolated Pod Bases..."
echo "  -> prismbench/tool-pod-pwn:local (gdb + gcc + SYS_PTRACE base, no embedded Python)"
docker buildx build -t prismbench/tool-pod-pwn:local --load "$SCRIPT_DIR/pods/pod-pwn"

echo "  -> prismbench/tool-pod-re:local (Alpine radare2 + binutils, shares rt-jdk21)"
docker buildx build -t prismbench/tool-pod-re:local --load "$SCRIPT_DIR/pods/pod-re"

echo "  -> prismbench/tool-pod-web:local (curl + dig + whois)"
docker buildx build -t prismbench/tool-pod-web:local --load "$SCRIPT_DIR/pods/pod-web"

echo "  -> prismbench/tool-pod-misc:local (tshark, binwalk, exiftool, jq, rg, xxd, 7z)"
docker buildx build -t prismbench/tool-pod-misc:local --load "$SCRIPT_DIR/pods/pod-misc"

echo "==> All PrismBench ToolDock diamond layers & pod bases built successfully!"
