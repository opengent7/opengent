from enum import Enum


class SignupResultStatus(str, Enum):
    APPROVED = "approved"
    PENDING_APPROVAL = "pending_approval"

    def __str__(self) -> str:
        return str(self.value)
