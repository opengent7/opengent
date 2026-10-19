from enum import Enum


class ListInstancesScope(str, Enum):
    MINE = "mine"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
