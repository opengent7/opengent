from enum import Enum


class ModelRouteMemberReasoningEffort(str, Enum):
    HIGH = "high"
    LOW = "low"
    MAX = "max"
    MEDIUM = "medium"
    VALUE_0 = ""
    XHIGH = "xhigh"

    def __str__(self) -> str:
        return str(self.value)
