from enum import Enum


class ListPlatformAuditLogsResult(str, Enum):
    FAILURE = "failure"
    SUCCESS = "success"

    def __str__(self) -> str:
        return str(self.value)
