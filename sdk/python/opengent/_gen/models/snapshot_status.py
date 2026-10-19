from enum import Enum


class SnapshotStatus(str, Enum):
    AVAILABLE = "available"
    DELETING = "deleting"
    FAILED = "failed"
    PENDING = "pending"
    UPLOADING = "uploading"

    def __str__(self) -> str:
        return str(self.value)
