from enum import Enum


class RuntimeVerificationCheckStatus(str, Enum):
    FAIL = "fail"
    PASS = "pass"
    SKIP = "skip"

    def __str__(self) -> str:
        return str(self.value)
