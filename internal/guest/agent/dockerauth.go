//go:build linux

package agent

import (
	"fmt"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The Docker configuration of docker-auth@1 (Config.Kit.DockerAuth).
//
// The daemon gives a Docker configuration with placeholder logins only,
// and sets DOCKER_CONFIG to guestproto.KitDockerConfigDir for the
// workload, each exec and each hook that declares it. The guest agent
// writes the file guestproto.KitDockerConfig before the install hooks
// (runKitInstall) and again as the kit step "docker-auth", after the kit
// files and before the startup hooks. Each write replaces the file, so a
// hook or a kit file cannot keep an old placeholder there. The file
// belongs to the workload user, with mode 0644, so that a Docker client
// can also add its own settings. The guest agent never logs the content.

func init() {
	registerFeature(guestproto.FeatureKitDockerAuth)
	registerKitStep("docker-auth", func(a *agent, kc *guestproto.KitConfig) error {
		return a.applyKitDockerAuth(kc)
	})
}

// applyKitDockerAuth writes the Docker configuration of the kits, when
// they have one.
func (a *agent) applyKitDockerAuth(kc *guestproto.KitConfig) error {
	if kc == nil || len(kc.DockerAuth) == 0 {
		return nil
	}
	f := guestproto.KitFile{Path: guestproto.KitDockerConfig, Content: kc.DockerAuth, Mode: 0o644, Overwrite: true}
	if err := a.writeKitFiles([]guestproto.KitFile{f}); err != nil {
		return fmt.Errorf("write the Docker configuration of docker-auth: %w", err)
	}
	return nil
}
