from enum import Enum


class ModelGatewayPluginCapabilityReason(str, Enum):
    DIGEST_MISMATCH = "digest_mismatch"
    NOT_VERIFIED = "not_verified"
    PLATFORM_DENIED = "platform_denied"
    TENANT_DISABLED = "tenant_disabled"

    def __str__(self) -> str:
        return str(self.value)
