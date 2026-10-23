from enum import Enum


class LlmUsageRequestProtocolPath(str, Enum):
    CHAT_COMPLETIONS = "chat_completions"
    EMBEDDINGS = "embeddings"
    MESSAGES = "messages"
    MODELS = "models"
    MODEL_GATEWAY = "model_gateway"
    OTHER = "other"
    RESPONSES = "responses"

    def __str__(self) -> str:
        return str(self.value)
