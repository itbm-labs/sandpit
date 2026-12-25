package sandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
)

func setDocker(te *testEnv, on bool) {
	te.setSettings(func(s *config.Settings) { s.Docker = &on })
}

func dockerOf(te *testEnv, id string) bool {
	sp := te.drv.spec(id)
	if sp.Docker != sp.Guest.Docker {
		te.t.Fatalf("spec Docker %v, guest Docker %v", sp.Docker, sp.Guest.Docker)
	}
	return sp.Docker
}

// The docker setting is for new sandboxes: a sandbox keeps the value of
// its create at each start.
func TestDockerSettingFixedAtCreate(t *testing.T) {
	te := newTestEnv(t)
	on := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "on"), Start: true})
	if !dockerOf(te, on.ID) {
		t.Fatal("no Docker with the default setting")
	}
	te.mustOp(te.m.Stop(bg, on.ID, time.Second))

	setDocker(te, false)
	te.mustOp(te.m.Start(bg, on.ID))
	if !dockerOf(te, on.ID) {
		t.Fatal("a sandbox lost Docker when the setting changed")
	}
	te.mustOp(te.m.Stop(bg, on.ID, time.Second))
	off := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "off"), Start: true})
	if dockerOf(te, off.ID) {
		t.Fatal("Docker in a new sandbox with the setting off")
	}
	te.mustOp(te.m.Stop(bg, off.ID, time.Second))

	setDocker(te, true)
	te.mustOp(te.m.Start(bg, off.ID))
	if dockerOf(te, off.ID) {
		t.Fatal("a sandbox got Docker when the setting changed")
	}
	te.mustOp(te.m.Stop(bg, off.ID, time.Second))
}

// With Docker, NO_PROXY has the addresses of the Docker networks: a client in
// the sandbox reaches a container directly, and the gateway cannot.
func TestDockerNoProxy(t *testing.T) {
	te := newTestEnv(t)
	for _, on := range []bool{true, false} {
		setDocker(te, on)
		sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, fmt.Sprint("docker-", on)), Start: true})
		env := te.drv.spec(sb.ID).Guest.Env
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if got := slices.Contains(strings.Split(env[k], ","), "172.16.0.0/12"); got != on {
				t.Errorf("docker %v: %s=%s", on, k, env[k])
			}
		}
	}
}

// The setting docker_container_ca applies at the next start of a sandbox
// that has Docker.
func TestDockerContainerCASetting(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "ca"), Start: true})
	if !te.drv.spec(sb.ID).Guest.DockerContainerCA {
		t.Error("the containers get no CA with the default setting")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	off := false
	te.setSettings(func(s *config.Settings) { s.DockerContainerCA = &off })
	te.mustOp(te.m.Start(bg, sb.ID))
	if te.drv.spec(sb.ID).Guest.DockerContainerCA {
		t.Error("the containers get the CA with the setting off")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	te.setSettings(func(s *config.Settings) { s.DockerContainerCA = nil })
	setDocker(te, false)
	no := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "no"), Start: true})
	if te.drv.spec(no.ID).Guest.DockerContainerCA {
		t.Error("a sandbox with no Docker has docker_container_ca")
	}
}

// A state file of an older daemon has no Docker value. The manager sets
// the value of the setting once, and keeps it.
func TestDockerSettingMigration(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "old")})
	te.m.Close()
	file := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]map[string]any
	if err := json.Unmarshal(stripVersion(data), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["sandbox"]["docker"]; !ok {
		t.Fatalf("no docker value in %s", data)
	}
	delete(raw["sandbox"], "docker")
	data, _ = json.Marshal(map[string]any{"version": stateVersion, "sandbox": raw["sandbox"], "agent": raw["agent"]})
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}

	setDocker(te, false)
	te.open(te.options())
	if got := te.get(sb.ID); got.Docker == nil || *got.Docker {
		t.Fatalf("Docker after the load = %v", got.Docker)
	}
	data, _ = os.ReadFile(file)
	raw = nil
	json.Unmarshal(stripVersion(data), &raw)
	if v, ok := raw["sandbox"]["docker"]; !ok || v != false {
		t.Fatalf("the state file has docker %v", v)
	}
	setDocker(te, true)
	te.mustOp(te.m.Start(bg, sb.ID))
	if dockerOf(te, sb.ID) {
		t.Fatal("the migrated sandbox got Docker")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// stripVersion removes the version number of a state file, so that the
// rest reads as objects.
func stripVersion(data []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil {
		return data
	}
	delete(m, "version")
	out, _ := json.Marshal(m)
	return out
}
