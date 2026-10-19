from enum import Enum


class SkillScope(str, Enum):
    PROJECT = "project"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
