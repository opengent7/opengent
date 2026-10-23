from enum import Enum


class ListLlmUsageRequestsStatus(str, Enum):
    ABORTED = "aborted"
    DENIED = "denied"
    FAILED = "failed"
    SUCCEEDED = "succeeded"

    def __str__(self) -> str:
        return str(self.value)
