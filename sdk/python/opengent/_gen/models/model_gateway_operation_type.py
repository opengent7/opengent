from enum import Enum


class ModelGatewayOperationType(str, Enum):
    ROTATE_INFERENCE_KEY = "rotate_inference_key"

    def __str__(self) -> str:
        return str(self.value)
