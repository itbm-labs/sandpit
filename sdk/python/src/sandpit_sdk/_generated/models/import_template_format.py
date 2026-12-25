from enum import StrEnum


class ImportTemplateFormat(StrEnum):
    IMPORT_TEMPLATE_PARAMS_FORMAT_DOCKER_ARCHIVE = "docker-archive"
    IMPORT_TEMPLATE_PARAMS_FORMAT_OCI_LAYOUT = "oci-layout"

    def __str__(self) -> str:
        return str(self.value)
