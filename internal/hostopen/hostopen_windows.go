//go:build windows

package hostopen

import (
	"path/filepath"
	"strings"
	"syscall"
)

// rundll32Entry is the entry point of url.dll that opens a URL with the
// default browser of the user.
const rundll32Entry = "url.dll,FileProtocolHandler"

// systemCommands returns "rundll32 url.dll,FileProtocolHandler", with the
// absolute path of rundll32.exe in the System32 folder of %SystemRoot%.
// Open never finds rundll32 in the PATH, so a program with the same name
// in another folder cannot take its place.
func systemCommands(_ func(string) (string, error), getenv func(string) string) [][]string {
	root := getenv("SystemRoot")
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\Windows`
	}
	return [][]string{{filepath.Join(root, "System32", "rundll32.exe"), rundll32Entry}}
}

// sysProcAttr starts the program in a new process group, so that a
// Ctrl-Break to the console of the daemon does not stop it.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// checkProgram accepts only a .exe or .com program. Windows runs a batch
// file (.bat or .cmd) with cmd.exe, and Go does not quote the arguments
// for cmd.exe. cmd.exe reads characters of the URL such as '&', '|' and
// '%' as commands, so the URL would not stay one argument. Windows removes
// dots and spaces at the end of a file name, so checkProgram removes them
// too before it reads the extension. A name with ':' (a data stream) is
// refused.
func checkProgram(path string) error {
	base := strings.TrimRight(filepath.Base(path), ". ")
	if strings.Contains(base, ":") {
		return errProgramType
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".exe", ".com":
		return nil
	}
	return errProgramType
}
