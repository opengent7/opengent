from enum import Enum


class RelaySettingsPlatformEntryChooser(str, Enum):
    BY_PLAN = "by_plan"
    SUPER_ADMIN_ONLY = "super_admin_only"
    TENANT_ADMIN = "tenant_admin"

    def __str__(self) -> str:
        return str(self.value)
