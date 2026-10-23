from enum import Enum


class ModelGatewaySyncResult(str, Enum):
    AUTH = "auth"
    BAD_REQUEST = "bad_request"
    DISABLED = "disabled"
    GATEWAY_UNAVAILABLE = "gateway_unavailable"
    INTERNAL = "internal"
    NO_ADDRESS = "no_address"
    NO_CREDENTIAL = "no_credential"
    OK = "ok"
    PLUGIN_UNAVAILABLE = "plugin_unavailable"
    RATE_LIMITED = "rate_limited"
    TIMEOUT = "timeout"
    UNHEALTHY = "unhealthy"
    UNSUPPORTED = "unsupported"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"

    def __str__(self) -> str:
        return str(self.value)
