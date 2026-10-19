from enum import Enum


class CapabilityAssignmentMode(str, Enum):
    DEFAULT = "default"
    DISABLED = "disabled"
    OPTIONAL = "optional"

    def __str__(self) -> str:
        return str(self.value)
