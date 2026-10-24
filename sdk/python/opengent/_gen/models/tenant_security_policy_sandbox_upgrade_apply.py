from enum import Enum


class TenantSecurityPolicySandboxUpgradeApply(str, Enum):
    AUTO_REBUILD = "auto_rebuild"
    ON_REBUILD = "on_rebuild"

    def __str__(self) -> str:
        return str(self.value)
