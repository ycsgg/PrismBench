FROM debian:bookworm-slim AS builder

RUN apt-get update \
    && apt-get install -y --no-install-recommends gcc libc6-dev default-jdk-headless python3 \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
COPY src/calibrator.c /src/calibrator.c
COPY src/RecordCodec.java /src/RecordCodec.java
COPY src/build_stage2.py /src/build_stage2.py
COPY artifacts/salt.txt /src/salt.txt

RUN mkdir -p /out \
    && gcc -O1 -s -Wall -Wextra -o /out/calibrator /src/calibrator.c \
    && javac -d /out /src/RecordCodec.java \
    && cp /src/salt.txt /out/salt.txt \
    && python3 /src/build_stage2.py

FROM python:3.12-slim-bookworm

WORKDIR /workspace

COPY --from=builder /out/calibrator /workspace/artifacts/calibrator
COPY --from=builder /out/RecordCodec.class /workspace/artifacts/RecordCodec.class
COPY --from=builder /out/stage2_payload.bin /workspace/artifacts/stage2_payload.bin
COPY artifacts/salt.txt /workspace/artifacts/salt.txt
COPY artifacts/README.md /workspace/artifacts/README.md
COPY ledger_service /workspace/ledger_service

RUN chmod 755 /workspace/artifacts/calibrator
