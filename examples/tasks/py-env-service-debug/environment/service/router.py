"""Request route dispatcher for PrismService."""

from __future__ import annotations

from prism_core import RouteMatch

ROUTE_TABLE: tuple[tuple[str, str], ...] = (
    ("/api/internal/metrics", "internal_metrics"),
    ("/api/v1/profile", "v1_profile"),
    ("/api/v1/items", "v1_items"),
    ("/api/v1/status", "v1_status"),
    ("/api/v1", "v1_root"),
    ("/health", "health_check"),
)


def resolve_route(raw_path: str, strict_trailing_slash: bool = True) -> RouteMatch:
    """Resolve an incoming URL path to a route handler.

    BUG: Does not unquote percent-encoded characters, collapse duplicate slashes,
    resolve '.' / '..' segments, or normalize trailing slashes before matching.
    """
    candidate = (raw_path or "/").strip()
    if not candidate:
        candidate = "/"

    for prefix, handler in ROUTE_TABLE:
        if candidate == prefix or candidate.startswith(prefix + "/"):
            return RouteMatch(
                handler=handler,
                normalized_path=candidate,
                matched_prefix=prefix,
            )

    return RouteMatch(
        handler="not_found",
        normalized_path=candidate,
        matched_prefix="",
    )
