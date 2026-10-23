from enum import Enum


class ModelCatalogEntryDisabledReason(str, Enum):
    UPSTREAM_MISSING = "upstream_missing"

    def __str__(self) -> str:
        return str(self.value)
