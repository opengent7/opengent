from enum import Enum


class RuntimeVersionStatus(str, Enum):
    BLOCKED = "blocked"
    DEPRECATED = "deprecated"
    PUBLISHED = "published"
    TESTING = "testing"

    def __str__(self) -> str:
        return str(self.value)
