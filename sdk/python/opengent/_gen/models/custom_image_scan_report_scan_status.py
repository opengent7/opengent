from enum import Enum


class CustomImageScanReportScanStatus(str, Enum):
    BLOCKED = "blocked"
    FAILED = "failed"
    PASSED = "passed"
    PENDING = "pending"
    WAIVED = "waived"

    def __str__(self) -> str:
        return str(self.value)
