//go:build linux || darwin

package helperproc

import (
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// RuntimeDirOf returns the runtime folder of the helper pid of the sandbox
// id: the folder of the vmm.json on its command line. It returns "" when
// pid is not a running "sandpit-vmm <subcommand> --config
// <runtime>/sb/<id>/vmm.json" process. <runtime> can be the runtime folder
// of an earlier daemon (paths.Paths.SandboxRuntimeDir).
func RuntimeDirOf(pid int, subcommand, id string) string {
	config, ok := helperConfig(pid, subcommand)
	if !ok {
		return ""
	}
	return sandboxDirOf(config, id)
}

// sandboxDirOf returns the folder of config when config is
// <runtime>/sb/<id>/vmm.json, else "".
func sandboxDirOf(config, id string) string {
	dir, name := filepath.Split(config)
	dir = filepath.Clean(dir)
	if id == "" || !filepath.IsAbs(config) || name != vmmconf.ConfigFile || filepath.Base(dir) != id || filepath.Base(filepath.Dir(dir)) != "sb" {
		return ""
	}
	return dir
}
