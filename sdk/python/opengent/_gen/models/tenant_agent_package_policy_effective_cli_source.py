from enum import Enum


class TenantAgentPackagePolicyEffectiveCliSource(str, Enum):
    IMAGE = "image"
    PACKAGE = "package"

    def __str__(self) -> str:
        return str(self.value)
