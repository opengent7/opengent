from enum import Enum


class EgressRuleSource(str, Enum):
    CAPABILITY = "capability"
    MANUAL = "manual"
    REQUEST = "request"

    def __str__(self) -> str:
        return str(self.value)
