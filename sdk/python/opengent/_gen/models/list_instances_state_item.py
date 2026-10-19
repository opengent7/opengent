from enum import Enum


class ListInstancesStateItem(str, Enum):
    ARCHIVED = "archived"
    DELETE_PENDING = "delete_pending"
    DELETING = "deleting"
    FAILED = "failed"
    HIBERNATED = "hibernated"
    HIBERNATING = "hibernating"
    PENDING = "pending"
    PROVISIONING = "provisioning"
    PURGED = "purged"
    REBUILDING = "rebuilding"
    RECLAIMING = "reclaiming"
    RESTARTING = "restarting"
    RUNNING = "running"
    SNAPSHOTTING = "snapshotting"
    STARTING = "starting"
    STOPPED = "stopped"
    STOPPING = "stopping"
    UNAVAILABLE = "unavailable"
    WAKING = "waking"

    def __str__(self) -> str:
        return str(self.value)
