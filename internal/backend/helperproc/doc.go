// Package helperproc holds the process code that the sandbox drivers
// share. A driver starts one helper process (sandpit-vmm) for each sandbox.
// The helper writes its PID file and its log into the runtime folder of the
// sandbox, and listens on a Unix socket in that folder.
//
// The helper can write to its runtime folder. A helper that an attacker
// controls can put a symbolic link, a FIFO or a large file there. So the
// functions of this package do not follow a symbolic link. They open only
// the file type that they expect, and they limit the bytes that they read.
//
// IsHelper and DialUnixNoFollow need Linux or macOS. ReadPIDFile, LogTail
// and CleanLogTail work on all Unix systems.
package helperproc
