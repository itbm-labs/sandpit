from enum import StrEnum


class SkillScope(StrEnum):
    SKILL_SCOPE_PROJECT = "project"
    SKILL_SCOPE_USER = "user"

    def __str__(self) -> str:
        return str(self.value)
