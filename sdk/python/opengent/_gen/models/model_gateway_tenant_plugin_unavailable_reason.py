from enum import Enum


class ModelGatewayTenantPluginUnavailableReason(str, Enum):
    DIGEST_MISMATCH = "digest_mismatch"
    PLATFORM_DENIED = "platform_denied"
    TENANT_DISABLED = "tenant_disabled"

    def __str__(self) -> str:
        return str(self.value)
