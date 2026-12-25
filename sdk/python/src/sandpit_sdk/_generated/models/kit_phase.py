from enum import StrEnum


class KitPhase(StrEnum):
    KIT_PHASE_INSTALL = "install"
    KIT_PHASE_RUNTIME = "runtime"

    def __str__(self) -> str:
        return str(self.value)
