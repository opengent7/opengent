from enum import Enum


class TenantSecurityPolicyBreakGlassApproval(str, Enum):
    NOTIFY = "notify"
    OWNER_APPROVAL = "owner_approval"

    def __str__(self) -> str:
        return str(self.value)
