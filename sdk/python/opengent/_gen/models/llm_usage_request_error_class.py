from enum import Enum


class LlmUsageRequestErrorClass(str, Enum):
    BAD_REQUEST = "bad_request"
    CLIENT_ABORTED = "client_aborted"
    DENIED = "denied"
    INTERNAL = "internal"
    NONE = "none"
    PLUGIN_DISABLED = "plugin_disabled"
    UPSTREAM_HTTP = "upstream_http"
    UPSTREAM_STREAM = "upstream_stream"
    UPSTREAM_UNREACHABLE = "upstream_unreachable"

    def __str__(self) -> str:
        return str(self.value)
