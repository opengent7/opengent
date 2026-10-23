from enum import Enum


class CustomImageBuildStatus(str, Enum):
    BUILDING = "building"
    CANCELLED = "cancelled"
    FAILED = "failed"
    PREPARING = "preparing"
    PRUNED = "pruned"
    PUBLISHING = "publishing"
    QUEUED = "queued"
    REJECTED = "rejected"
    SCANNING = "scanning"
    SUCCEEDED = "succeeded"
    VERIFYING = "verifying"

    def __str__(self) -> str:
        return str(self.value)
