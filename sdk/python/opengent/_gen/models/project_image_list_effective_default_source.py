from enum import Enum


class ProjectImageListEffectiveDefaultSource(str, Enum):
    PROJECT_DEFAULT = "project_default"
    STANDARD = "standard"
    TENANT_DEFAULT = "tenant_default"

    def __str__(self) -> str:
        return str(self.value)
