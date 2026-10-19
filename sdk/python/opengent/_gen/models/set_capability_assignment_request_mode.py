from enum import Enum


class SetCapabilityAssignmentRequestMode(str, Enum):
    DEFAULT = "default"
    DISABLED = "disabled"
    INHERIT = "inherit"
    OPTIONAL = "optional"

    def __str__(self) -> str:
        return str(self.value)
