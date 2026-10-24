from enum import Enum


class SandboxPlatformEntryMigration(str, Enum):
    KEEP_UNTIL_REBUILD = "keep_until_rebuild"
    REBUILD_ON_NEXT_WAKE = "rebuild_on_next_wake"

    def __str__(self) -> str:
        return str(self.value)
