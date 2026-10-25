from enum import Enum


class UpdateTenantAgentPackagePolicyRequestCliSource(str, Enum):
    IMAGE = "image"
    INHERIT = "inherit"
    PACKAGE = "package"

    def __str__(self) -> str:
        return str(self.value)
