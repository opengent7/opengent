from enum import Enum


class DetectModelGatewayProtocolsRequestBaseApi(str, Enum):
    ANTHROPIC = "anthropic"
    CHAT = "chat"
    RESPONSES = "responses"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
