# Migration Artifacts Directory

Contents:
- `calibrator`: Compiled CLI calibration binary. Reads three space-separated integers `a b c` from stdin and emits `STAGE1_KEY=<32-hex>` on a valid calibration vector.
- `RecordCodec.class`: Compiled Java bytecode implementing `RecordCodec.decode(byte[] payload, String stage1Key, String salt)`.
- `stage2_payload.bin`: Encoded Stage 2 JSON record.
- `salt.txt`: Codec salt parameter paired with `STAGE1_KEY`.
