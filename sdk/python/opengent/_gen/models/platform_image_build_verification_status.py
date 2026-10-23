from enum import Enum


class PlatformImageBuildVerificationStatus(str, Enum):
    FAILED = "failed"
    PASSED = "passed"
    PENDING = "pending"
    RUNNING = "running"
    SKIPPED = "skipped"

    def __str__(self) -> str:
        return str(self.value)
