"""Runtime INI configuration loader for PrismService."""

from __future__ import annotations

import configparser
from dataclasses import dataclass

from prism_core import DEFAULT_CONFIG_PATH, DEFAULTS_SECTION, PRODUCTION_SECTION


@dataclass(frozen=True)
class RuntimeConfig:
    signing_salt: str
    cache_ttl_sec: int
    strict_trailing_slash: bool


def _clean_value(raw: str) -> str:
    return raw.strip().strip('"').strip("'")


def load_runtime_config(
    config_path: str = DEFAULT_CONFIG_PATH,
    section: str = PRODUCTION_SECTION,
) -> RuntimeConfig:
    """Load runtime configuration from an INI file.

    BUG: Currently reads only from [defaults] and ignores [production] overrides.
    """
    parser = configparser.ConfigParser()
    read_files = parser.read(config_path, encoding="utf-8")
    if not read_files:
        raise FileNotFoundError(f"Configuration file not found: {config_path}")

    if DEFAULTS_SECTION not in parser:
        raise KeyError(f"Missing [{DEFAULTS_SECTION}] section in {config_path}")

    defaults = parser[DEFAULTS_SECTION]
    signing_salt = _clean_value(defaults["signing_salt"])
    cache_ttl_sec = int(_clean_value(defaults["cache_ttl_sec"]))
    strict_trailing_slash = _clean_value(defaults["strict_trailing_slash"]).lower() in (
        "1",
        "true",
        "yes",
        "on",
    )

    return RuntimeConfig(
        signing_salt=signing_salt,
        cache_ttl_sec=cache_ttl_sec,
        strict_trailing_slash=strict_trailing_slash,
    )
