from enum import Enum


class TenantAgentPackagePolicyCliSource(str, Enum):
    IMAGE = "image"
    INHERIT = "inherit"
    PACKAGE = "package"

    def __str__(self) -> str:
        return str(self.value)
