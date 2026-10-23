from enum import Enum


class SandboxCheckWarningsItem(str, Enum):
    PLATFORM_ENTRY_PRIVATE = "platform_entry_private"

    def __str__(self) -> str:
        return str(self.value)
