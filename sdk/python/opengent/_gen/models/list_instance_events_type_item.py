from enum import Enum


class ListInstanceEventsTypeItem(str, Enum):
    INSTANCE_UPDATED = "instance.updated"
    INSTANCE_WARNING = "instance.warning"
    OPERATION_UPDATED = "operation.updated"

    def __str__(self) -> str:
        return str(self.value)
