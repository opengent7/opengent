from enum import Enum


class ListBreakGlassGrantsKind(str, Enum):
    BREAK_GLASS = "break_glass"
    SHARE = "share"

    def __str__(self) -> str:
        return str(self.value)
