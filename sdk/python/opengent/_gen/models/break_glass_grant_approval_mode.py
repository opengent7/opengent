from enum import Enum


class BreakGlassGrantApprovalMode(str, Enum):
    NOTIFY = "notify"
    OWNER_APPROVAL = "owner_approval"

    def __str__(self) -> str:
        return str(self.value)
