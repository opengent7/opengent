from enum import Enum


class OperationType(str, Enum):
    CREATE = "create"
    DELETE = "delete"
    HIBERNATE = "hibernate"
    KEEP_AWAKE = "keep_awake"
    PURGE = "purge"
    REBUILD = "rebuild"
    RECLAIM = "reclaim"
    RESTART = "restart"
    RESTORE = "restore"
    RETRY = "retry"
    SNAPSHOT = "snapshot"
    START = "start"
    STOP = "stop"
    UNDELETE = "undelete"
    WAKE = "wake"

    def __str__(self) -> str:
        return str(self.value)
