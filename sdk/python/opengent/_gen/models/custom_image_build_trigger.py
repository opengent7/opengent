from enum import Enum


class CustomImageBuildTrigger(str, Enum):
    MANUAL = "manual"
    RESCAN = "rescan"
    REVISION = "revision"
    RUNTIME_BLOCKED = "runtime_blocked"
    RUNTIME_PUBLISHED = "runtime_published"

    def __str__(self) -> str:
        return str(self.value)
