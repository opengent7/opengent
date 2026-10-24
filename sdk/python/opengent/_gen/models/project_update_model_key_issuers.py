from enum import Enum


class ProjectUpdateModelKeyIssuers(str, Enum):
    ALL_MEMBERS = "all_members"
    INHERIT = "inherit"
    PROJECT_ADMINS = "project_admins"

    def __str__(self) -> str:
        return str(self.value)
