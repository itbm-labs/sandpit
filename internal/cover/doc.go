// Package cover keeps the shadow files and the shadow folders of a sandbox
// over their paths in the workspace.
//
// A shadow is a mount over a path of the workspace. The kernel removes a
// mount when a program in another mount namespace deletes or replaces its
// mount point. Many host programs replace a file and do not write to it: an
// editor or a script writes ".env.tmp" and renames it to ".env". Then the
// mount over .env is gone, and the sandbox could read the new file. The
// same occurs with "rm -rf node_modules" and an install on the host.
//
// Keep looks at each path, and mounts the shadow again when another file or
// folder is there. It runs in two places:
//
//   - gVisor: in the process "sandpit-vmm shadow-keep", next to the helper.
//     It mounts on a shared mount of the workspace, and the mount goes from
//     there to the namespace of the gofer (internal/vmm/shadow_linux.go).
//     An inotify watch on the folders of the path tells a change at once.
//   - microVM: in the guest agent. virtio-fs has no events for the changes
//     of the host, so the guest agent looks one time each second (Poll). It
//     asks the host for the name each time (Options.Revalidate). Thus the
//     guest kernel does not use up the lifetime of the name, and no other
//     program is the first to see the new file.
//
// Between the change and the new mount, there is a short time in which the
// path is open. A program in the sandbox that reads the path again and again
// can see the new file in this time.
//
// Keep never makes a file or a folder: when the host deletes the path, there
// is nothing to cover. It follows no symbolic link on the path.
package cover
