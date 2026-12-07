from enum import Enum


class ModelRouteSinkMode(str, Enum):
    KEEP = "keep"
    SINK = "sink"

    def __str__(self) -> str:
        return str(self.value)
