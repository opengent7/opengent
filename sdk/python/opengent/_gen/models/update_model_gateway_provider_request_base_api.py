from enum import Enum


class UpdateModelGatewayProviderRequestBaseApi(str, Enum):
    ANTHROPIC = "anthropic"
    CHAT = "chat"
    RESPONSES = "responses"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
