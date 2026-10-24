from enum import Enum


class ModelGatewayManagementProbeResult(str, Enum):
    AUTH = "auth"
    BACKEND_PRECONDITION = "backend_precondition"
    BAD_REQUEST = "bad_request"
    BUNDLED_BACKEND = "bundled_backend"
    DISABLED = "disabled"
    IDENTITY_MISMATCH = "identity_mismatch"
    INTERNAL = "internal"
    ISOLATION_REQUIRED = "isolation_required"
    MANAGEMENT_FORBIDDEN = "management_forbidden"
    MANAGEMENT_NOT_CONFIGURED = "management_not_configured"
    NOT_PRIVILEGED = "not_privileged"
    NO_ADDRESS = "no_address"
    NO_CREDENTIAL = "no_credential"
    OK = "ok"
    PENDING = "pending"
    PLUGIN_UNAVAILABLE = "plugin_unavailable"
    PRIVILEGED_CREDENTIAL = "privileged_credential"
    RATE_LIMITED = "rate_limited"
    SHARED_BACKEND = "shared_backend"
    TIMEOUT = "timeout"
    UNAVAILABLE = "unavailable"
    UNHEALTHY = "unhealthy"
    UNSUPPORTED = "unsupported"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
