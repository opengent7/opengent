from enum import Enum


class RuntimeVerificationStatus(str, Enum):
    FAILED = "failed"
    PASSED = "passed"
    PENDING = "pending"
    RUNNING = "running"

    def __str__(self) -> str:
        return str(self.value)
