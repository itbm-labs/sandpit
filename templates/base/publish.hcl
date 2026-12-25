# publish.hcl adds the names, the attestations and the push to the base
# templates of templates/docker-bake.hcl. CI uses it on the main branch (see
# .github/workflows/templates.yml). Run it from the root of the repository:
#
#   REGISTRY=registry.example.com/sandpit docker buildx bake --push \
#     --file templates/docker-bake.hcl --file templates/base/publish.hcl base-slim base-docker base
#
# Without --push, the build only fills the build cache.
#
# The layers use zstd. For the same files, a zstd layer is smaller than a
# gzip layer, and the daemon unpacks it faster. Level 15 selects the best
# compression of BuildKit, as each level from 9 does. force-compression also
# compresses the layer of the Debian image again, which Docker Hub has with
# gzip. Docker Engine 23 and later, containerd, Podman and Sandpit can read
# the images.

variable "REGISTRY" {
  default = "ghcr.io/itbm-labs/sandpit"
}

# The template version is the start of each tag.
variable "TEMPLATE_VERSION" {
  default = "1"
}

# DATE adds a second tag with the date of the build, for example 20261224.
variable "DATE" {
  default = ""
}

# REVISION is the Git commit of the build.
variable "REVISION" {
  default = ""
}

# With BY_DIGEST=true, the images get no tag, only a digest. CI builds each
# platform on a computer of its own, and then makes one image index with the
# tags from the digests.
variable "BY_DIGEST" {
  default = false
}

# tags returns the names of the base template with the tag suffix suffix, for
# example base:1-slim and base:1-20261224-slim.
function "tags" {
  params = [suffix]
  result = BY_DIGEST ? ["${REGISTRY}/base"] : concat(
    ["${REGISTRY}/base:${TEMPLATE_VERSION}${suffix}"],
    DATE == "" ? [] : ["${REGISTRY}/base:${TEMPLATE_VERSION}-${DATE}${suffix}"],
  )
}

target "_base" {
  labels = {
    "org.opencontainers.image.revision" = REVISION
  }
  attest = ["type=provenance,mode=max", "type=sbom"]
  output = ["type=image,oci-mediatypes=true,compression=zstd,compression-level=15,force-compression=true${BY_DIGEST ? ",push-by-digest=true,name-canonical=true" : ""}"]
}

target "base-slim" {
  tags = tags("-slim")
}

target "base-docker" {
  tags = tags("-docker")
}

target "base" {
  tags = tags("")
}
