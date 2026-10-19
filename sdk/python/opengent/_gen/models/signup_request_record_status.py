from enum import Enum


class SignupRequestRecordStatus(str, Enum):
    APPROVED = "approved"
    EXPIRED = "expired"
    PENDING_APPROVAL = "pending_approval"
    PENDING_EMAIL = "pending_email"
    REJECTED = "rejected"

    def __str__(self) -> str:
        return str(self.value)
