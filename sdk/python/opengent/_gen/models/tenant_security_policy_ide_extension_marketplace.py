from enum import Enum


class TenantSecurityPolicyIdeExtensionMarketplace(str, Enum):
    CUSTOM = "custom"
    DEFAULT = "default"
    DISABLED = "disabled"

    def __str__(self) -> str:
        return str(self.value)
