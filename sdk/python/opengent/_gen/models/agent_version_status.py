from enum import Enum


class AgentVersionStatus(str, Enum):
    BLOCKED = "blocked"
    DEPRECATED = "deprecated"
    DISCOVERED = "discovered"
    PUBLISHED = "published"
    TESTING = "testing"
    VERIFIED = "verified"

    def __str__(self) -> str:
        return str(self.value)
