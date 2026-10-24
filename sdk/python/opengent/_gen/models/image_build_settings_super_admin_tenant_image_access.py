from enum import Enum


class ImageBuildSettingsSuperAdminTenantImageAccess(str, Enum):
    FULL = "full"
    READ_ONLY = "read_only"

    def __str__(self) -> str:
        return str(self.value)
