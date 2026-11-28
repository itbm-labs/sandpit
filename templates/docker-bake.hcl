# docker-bake.hcl builds all the official templates in one run. Each agent
# template builds on the base template of the same run, not on the
# published base image. CI uses this file for pull requests, which do not
# push images. Run it from the root of the repository:
#
#   docker buildx bake --file templates/docker-bake.hcl
#
# PLATFORMS is a comma-separated list of the target platforms. The default
# is linux/amd64,linux/arm64. The build keeps the images in the build cache
# only. To get an image, add an output, for example
# --set claude-code.output=type=docker.

variable "PLATFORMS" {
  default = "linux/amd64,linux/arm64"
}

group "default" {
  targets = ["base", "claude-code", "codex", "gemini"]
}

target "base" {
  context   = "templates/base"
  platforms = split(",", PLATFORMS)
}

# The agent templates get the base target of this file as the build context
# "sandpit-base", and BASE_IMAGE selects it.
target "_agent" {
  platforms = split(",", PLATFORMS)
  contexts = {
    sandpit-base = "target:base"
  }
  args = {
    BASE_IMAGE = "sandpit-base"
  }
}

target "claude-code" {
  inherits = ["_agent"]
  context  = "templates/claude-code"
}

target "codex" {
  inherits = ["_agent"]
  context  = "templates/codex"
}

target "gemini" {
  inherits = ["_agent"]
  context  = "templates/gemini"
}
