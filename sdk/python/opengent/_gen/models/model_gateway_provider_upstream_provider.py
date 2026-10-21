from enum import Enum


class ModelGatewayProviderUpstreamProvider(str, Enum):
    ANTHROPIC = "anthropic"
    GEMINI = "gemini"
    OPENAI = "openai"
    OPENAI_COMPATIBLE = "openai_compatible"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
