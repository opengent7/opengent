from enum import Enum


class SnapshotType(str, Enum):
    MANUAL = "manual"
    PRE_REBUILD = "pre_rebuild"
    RECLAIM = "reclaim"
    SCHEDULED = "scheduled"

    def __str__(self) -> str:
        return str(self.value)
