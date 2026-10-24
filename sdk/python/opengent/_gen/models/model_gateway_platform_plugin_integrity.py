from enum import Enum


class ModelGatewayPlatformPluginIntegrity(str, Enum):
    DIGEST_MISMATCH = "digest_mismatch"
    VERIFIED = "verified"

    def __str__(self) -> str:
        return str(self.value)
