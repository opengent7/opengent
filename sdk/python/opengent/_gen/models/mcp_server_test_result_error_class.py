from enum import Enum


class McpServerTestResultErrorClass(str, Enum):
    AUTH = "auth"
    FORBIDDEN_ADDRESS = "forbidden_address"
    INTERNAL = "internal"
    MISSING_SECRET = "missing_secret"
    RATE_LIMITED = "rate_limited"
    TIMEOUT = "timeout"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"

    def __str__(self) -> str:
        return str(self.value)
