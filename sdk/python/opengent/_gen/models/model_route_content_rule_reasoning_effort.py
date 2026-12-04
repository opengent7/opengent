from enum import Enum


class ModelRouteContentRuleReasoningEffort(str, Enum):
    HIGH = "high"
    LOW = "low"
    MAX = "max"
    MEDIUM = "medium"
    NONE = "none"
    VALUE_0 = ""

    def __str__(self) -> str:
        return str(self.value)
