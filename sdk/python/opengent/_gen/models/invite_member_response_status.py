from enum import Enum


class InviteMemberResponseStatus(str, Enum):
    INVITED = "invited"
    JOINED = "joined"

    def __str__(self) -> str:
        return str(self.value)
