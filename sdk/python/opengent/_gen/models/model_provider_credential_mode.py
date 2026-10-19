from enum import Enum


class ModelProviderCredentialMode(str, Enum):
    DIRECT = "direct"
    SUBSTITUTE = "substitute"

    def __str__(self) -> str:
        return str(self.value)
