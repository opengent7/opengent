from enum import Enum


class GatewayMcpRemoteTransport(str, Enum):
    SSE = "sse"
    STREAMABLE_HTTP = "streamable_http"

    def __str__(self) -> str:
        return str(self.value)
