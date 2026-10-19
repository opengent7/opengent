from enum import Enum


class GetSignupOptionsResponse200Mode(str, Enum):
    APPROVAL = "approval"
    DISABLED = "disabled"
    OPEN = "open"

    def __str__(self) -> str:
        return str(self.value)
