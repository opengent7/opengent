from enum import Enum


class RuntimeVerificationSummaryStatus(str, Enum):
    FAILED = "failed"
    PASSED = "passed"
    PENDING = "pending"
    RUNNING = "running"

    def __str__(self) -> str:
        return str(self.value)
