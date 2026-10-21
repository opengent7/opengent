from enum import Enum


class ModelCatalogEntrySource(str, Enum):
    DISCOVERED = "discovered"
    MANUAL = "manual"

    def __str__(self) -> str:
        return str(self.value)
