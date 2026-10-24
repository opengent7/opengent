from enum import Enum


class TenantSecurityPolicyModelVirtualKeyIssuers(str, Enum):
    ALL_MEMBERS = "all_members"
    PROJECT_ADMINS = "project_admins"

    def __str__(self) -> str:
        return str(self.value)
