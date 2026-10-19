from enum import Enum


class UpdateServiceAccountRequestRole(str, Enum):
    PROJECT_ADMIN = "project_admin"
    PROJECT_MEMBER = "project_member"
    TENANT_ADMIN = "tenant_admin"

    def __str__(self) -> str:
        return str(self.value)
