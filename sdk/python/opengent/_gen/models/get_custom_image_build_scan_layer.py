from enum import Enum


class GetCustomImageBuildScanLayer(str, Enum):
    ADDED = "added"
    BASE = "base"

    def __str__(self) -> str:
        return str(self.value)
