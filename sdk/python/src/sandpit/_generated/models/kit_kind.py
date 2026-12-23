from enum import StrEnum


class KitKind(StrEnum):
    KIT_KIND_MIXIN = "mixin"
    KIT_KIND_WORKLOAD = "workload"

    def __str__(self) -> str:
        return str(self.value)
