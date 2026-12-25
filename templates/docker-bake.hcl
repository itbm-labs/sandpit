# docker-bake.hcl builds all the official templates in one run. Each agent
# template builds on the base template of the same run, not on the
# published base image. CI uses this file to check the Dockerfiles. It
# does not push images. Run it from the root of the repository:
#
#   docker buildx bake --file templates/docker-bake.hcl
#
# PLATFORMS is a comma-separated list of the target platforms. The default
# is linux/amd64,linux/arm64. The build keeps the images in the build cache
# only. To get an image, add an output, for example
# --set claude-code.output=type=docker.
#
# To build one agent template on another base image, for example the
# published one, replace the context "sandpit-base":
#
#   docker buildx bake --file templates/docker-bake.hcl \
#     --set copilot.contexts.sandpit-base=docker-image://ghcr.io/itbm-labs/sandpit/base:1 copilot

variable "PLATFORMS" {
  default = "linux/amd64,linux/arm64"
}

group "default" {
  targets = ["base", "antigravity", "claude-code", "codex", "copilot", "cursor", "docker-agent", "droid", "gemini", "goose", "grok", "kiro", "opencode", "pi"]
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

target "antigravity" {
  inherits = ["_agent"]
  context  = "templates/antigravity"
}

target "claude-code" {
  inherits = ["_agent"]
  context  = "templates/claude-code"
}

target "codex" {
  inherits = ["_agent"]
  context  = "templates/codex"
}

target "copilot" {
  inherits = ["_agent"]
  context  = "templates/copilot"
}

target "cursor" {
  inherits = ["_agent"]
  context  = "templates/cursor"
}

target "docker-agent" {
  inherits = ["_agent"]
  context  = "templates/docker-agent"
}

target "droid" {
  inherits = ["_agent"]
  context  = "templates/droid"
}

target "gemini" {
  inherits = ["_agent"]
  context  = "templates/gemini"
}

target "goose" {
  inherits = ["_agent"]
  context  = "templates/goose"
}

target "grok" {
  inherits = ["_agent"]
  context  = "templates/grok"
}

target "kiro" {
  inherits = ["_agent"]
  context  = "templates/kiro"
}

target "opencode" {
  inherits = ["_agent"]
  context  = "templates/opencode"
}

target "pi" {
  inherits = ["_agent"]
  context  = "templates/pi"
}
