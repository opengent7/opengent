from enum import Enum


class ModelGatewayManagementProbeResult(str, Enum):
    AUTH = "auth"
    BACKEND_PRECONDITION = "backend_precondition"
    BAD_REQUEST = "bad_request"
    DISABLED = "disabled"
    IDENTITY_MISMATCH = "identity_mismatch"
    INTERNAL = "internal"
    ISOLATION_REQUIRED = "isolation_required"
    MANAGEMENT_FORBIDDEN = "management_forbidden"
    MANAGEMENT_NOT_CONFIGURED = "management_not_configured"
    NO_ADDRESS = "no_address"
    NO_CREDENTIAL = "no_credential"
    OK = "ok"
    PENDING = "pending"
    PLUGIN_UNAVAILABLE = "plugin_unavailable"
    PRIVILEGED_CREDENTIAL = "privileged_credential"
    RATE_LIMITED = "rate_limited"
    TIMEOUT = "timeout"
    UNAVAILABLE = "unavailable"
    UNHEALTHY = "unhealthy"
    UNSUPPORTED = "unsupported"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
