from enum import Enum


class McpProxyRequestStatus(str, Enum):
    ABORTED = "aborted"
    DENIED = "denied"
    FAILED = "failed"
    OK = "ok"
    UPSTREAM_ERROR = "upstream_error"

    def __str__(self) -> str:
        return str(self.value)
