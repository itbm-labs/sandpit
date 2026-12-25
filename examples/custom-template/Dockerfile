# syntax=docker/dockerfile:1
#
# The Sandpit base template with more tools. See README.md in this folder.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

# Install the tools as root, in the system folders. At start, Sandpit gives
# the user "agent" the user ID of your host user, so do not install tools in
# its home folder.
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends graphviz shellcheck \
 && rm -rf /var/lib/apt/lists/*

# Sandpit starts the agent as this user, in this folder.
USER agent
WORKDIR /home/agent/workspace
