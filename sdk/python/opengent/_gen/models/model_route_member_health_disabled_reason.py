from enum import Enum


class ModelRouteMemberHealthDisabledReason(str, Enum):
    CATALOG_DISABLED = "catalog_disabled"
    MEMBER_DISABLED = "member_disabled"
    PLUGIN_DISABLED = "plugin_disabled"
    PROJECT_SCOPE_MISMATCH = "project_scope_mismatch"
    PROVIDER_DISABLED = "provider_disabled"
    PROVIDER_MISSING = "provider_missing"
    ROUTE_GROUP_DISABLED = "route_group_disabled"

    def __str__(self) -> str:
        return str(self.value)
