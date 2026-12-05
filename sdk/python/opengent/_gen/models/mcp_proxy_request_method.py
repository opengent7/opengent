from enum import Enum


class McpProxyRequestMethod(str, Enum):
    DELETE = "DELETE"
    GET = "GET"
    OTHER = "OTHER"
    POST = "POST"

    def __str__(self) -> str:
        return str(self.value)
