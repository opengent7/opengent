from enum import Enum


class ModelGatewayPolicyProtocol(str, Enum):
    ANTHROPIC = "anthropic"
    CHAT = "chat"
    RESPONSES = "responses"

    def __str__(self) -> str:
        return str(self.value)
