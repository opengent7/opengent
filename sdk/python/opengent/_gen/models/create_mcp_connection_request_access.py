from enum import Enum


class CreateMcpConnectionRequestAccess(str, Enum):
    APPROVAL_REQUIRED = "approval-required"
    AUTO = "auto"
    AUTO_ACCEPT_EDITS = "auto-accept-edits"
    FULL_ACCESS = "full-access"
    READ_ONLY = "read-only"

    def __str__(self) -> str:
        return str(self.value)
