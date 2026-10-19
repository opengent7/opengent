from enum import Enum


class SSOConfigInputDefaultRole(str, Enum):
    AUDITOR = "auditor"
    MEMBER = "member"
    TENANT_ADMIN = "tenant_admin"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
