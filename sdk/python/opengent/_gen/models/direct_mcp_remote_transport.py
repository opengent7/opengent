from enum import Enum


class DirectMcpRemoteTransport(str, Enum):
    SSE = "sse"
    STREAMABLE_HTTP = "streamable_http"

    def __str__(self) -> str:
        return str(self.value)
