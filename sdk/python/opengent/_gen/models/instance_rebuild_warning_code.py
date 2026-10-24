from enum import Enum


class InstanceRebuildWarningCode(str, Enum):
    REBUILD_DATA_NOT_PROTECTED = "rebuild_data_not_protected"

    def __str__(self) -> str:
        return str(self.value)
