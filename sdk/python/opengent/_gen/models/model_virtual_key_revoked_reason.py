from enum import Enum


class ModelVirtualKeyRevokedReason(str, Enum):
    MEMBER_DISABLED = "member_disabled"
    OWNER = "owner"
    PROJECT_ARCHIVED = "project_archived"
    PROJECT_MEMBER_REMOVED = "project_member_removed"
    SCOPE_REDUCED = "scope_reduced"
    TENANT_ADMIN = "tenant_admin"

    def __str__(self) -> str:
        return str(self.value)
