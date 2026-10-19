from enum import Enum


class CapabilityMode(str, Enum):
    DEFAULT = "default"
    OPTIONAL = "optional"

    def __str__(self) -> str:
        return str(self.value)
