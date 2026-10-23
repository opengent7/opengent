from enum import Enum


class CustomImageRevisionApprovalStatus(str, Enum):
    APPROVED = "approved"
    NOT_REQUIRED = "not_required"
    PENDING = "pending"
    REJECTED = "rejected"

    def __str__(self) -> str:
        return str(self.value)
