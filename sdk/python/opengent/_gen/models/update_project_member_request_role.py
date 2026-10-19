from enum import Enum


class UpdateProjectMemberRequestRole(str, Enum):
    PROJECT_ADMIN = "project_admin"
    PROJECT_MEMBER = "project_member"

    def __str__(self) -> str:
        return str(self.value)
