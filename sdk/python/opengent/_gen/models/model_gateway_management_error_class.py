from enum import Enum


class ModelGatewayManagementErrorClass(str, Enum):
    AUTH = "auth"
    BACKEND_PRECONDITION = "backend_precondition"
    BAD_REQUEST = "bad_request"
    DISABLED = "disabled"
    INTERNAL = "internal"
    ISOLATION_REQUIRED = "isolation_required"
    MANAGEMENT_FORBIDDEN = "management_forbidden"
    MANAGEMENT_NOT_CONFIGURED = "management_not_configured"
    NO_ADDRESS = "no_address"
    NO_CREDENTIAL = "no_credential"
    PLUGIN_UNAVAILABLE = "plugin_unavailable"
    RATE_LIMITED = "rate_limited"
    TIMEOUT = "timeout"
    UNHEALTHY = "unhealthy"
    UNSUPPORTED = "unsupported"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"

    def __str__(self) -> str:
        return str(self.value)
