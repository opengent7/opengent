from enum import Enum


class ModelRouteCooldownReason(str, Enum):
    AUTH = "auth"
    RATE_LIMITED = "rate_limited"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"

    def __str__(self) -> str:
        return str(self.value)
