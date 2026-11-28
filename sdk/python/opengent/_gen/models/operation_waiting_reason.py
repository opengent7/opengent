from enum import Enum


class OperationWaitingReason(str, Enum):
    NO_CAPACITY = "NO_CAPACITY"
    UNSCHEDULABLE = "UNSCHEDULABLE"

    def __str__(self) -> str:
        return str(self.value)
