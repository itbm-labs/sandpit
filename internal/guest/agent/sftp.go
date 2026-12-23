//go:build linux

package agent

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/pkg/sftp"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The sftp subsystem of the SSH server.
//
// The SFTP server (github.com/pkg/sftp) runs in a child process, not in
// the guest agent, so that each file access has the permissions of the
// SSH user. The agent starts sandpit-init again (sftpExe) as root, with
// the program name guestproto.SFTPServerName and the user in the
// arguments. The child (SFTPServer):
//
//  1. sets no_new_privs on its threads, so that no exec can give it more
//     privileges,
//  2. changes to the user: supplementary groups, then group, then user,
//  3. checks the real, effective and saved IDs, and checks that it cannot
//     become root again,
//  4. goes to the home folder of the user (else "/"), and serves SFTP on
//     its stdin and stdout until the client ends the session.
//
// A child that does not start as root must already have the IDs of the
// user (the guest agent tests, which do not run as root).

// sftpExe is the program of the SFTP child: this binary.
var sftpExe = "/proc/self/exe"

const (
	// maxSFTPGroups is the largest number of supplementary groups of the
	// SFTP child.
	maxSFTPGroups = 256
	// maxSFTPHome is the largest length of the home folder of the SFTP
	// child.
	maxSFTPHome = 4096
)

// startSFTP starts the SFTP child for the user of the connection.
func (s *sshSession) startSFTP() error {
	a := s.c.a
	u, err := a.sys.lookupUser(s.c.spec)
	if err != nil {
		return err
	}
	if len(u.Groups) > maxSFTPGroups {
		return fmt.Errorf("the user has more than %d groups", maxSFTPGroups)
	}
	home := u.Home
	if !validSFTPHome(home) {
		home = "/"
	}
	groups := make([]string, len(u.Groups))
	for i, g := range u.Groups {
		groups[i] = strconv.FormatUint(uint64(g), 10)
	}
	argv := []string{
		guestproto.SFTPServerName,
		"--uid=" + strconv.Itoa(u.UID),
		"--gid=" + strconv.Itoa(u.GID),
		"--groups=" + strings.Join(groups, ","),
		"--home=" + home,
	}
	env := []string{"PATH=" + defaultPath, "HOME=" + home, "USER=" + u.Name, "LOGNAME=" + u.Name}
	child, err := s.openPipes()
	if err != nil {
		return err
	}
	defer closeAll(child)
	// No credential: the child starts as root and changes to the user
	// itself.
	attr := &syscall.ProcAttr{
		Dir:   "/",
		Env:   env,
		Files: []uintptr{child[0].Fd(), child[1].Fd(), child[2].Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	}
	if err := s.spawn(sftpExe, argv, attr); err != nil {
		return err
	}
	a.log.printf("ssh: connection %d: started the SFTP server as %s, pid %d", s.c.id, u.Name, s.pid)
	return nil
}

// validSFTPHome tells if p can be the home folder of the SFTP child: a
// clean absolute path with no NUL byte.
func validSFTPHome(p string) bool {
	return p != "" && len(p) <= maxSFTPHome && filepath.IsAbs(p) && filepath.Clean(p) == p &&
		strings.IndexByte(p, 0) < 0
}

// sftpOptions are the arguments of the SFTP child.
type sftpOptions struct {
	uid, gid uint32
	groups   []uint32
	home     string
}

// parseSFTPArgs reads the arguments of the SFTP child: --uid, --gid,
// --groups (a list of group IDs with commas) and --home.
func parseSFTPArgs(args []string) (sftpOptions, error) {
	fs := flag.NewFlagSet(guestproto.SFTPServerName, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	uid := fs.String("uid", "", "")
	gid := fs.String("gid", "", "")
	groups := fs.String("groups", "", "")
	home := fs.String("home", "/", "")
	// The flag errors can quote the arguments, so the error is fixed text.
	if err := fs.Parse(args); err != nil {
		return sftpOptions{}, errors.New("the arguments are not valid")
	}
	if fs.NArg() != 0 {
		return sftpOptions{}, errors.New("the arguments are not valid")
	}
	var o sftpOptions
	var ok bool
	if o.uid, ok = parseSFTPID(*uid); !ok {
		return sftpOptions{}, errors.New("the user ID is not valid")
	}
	if o.gid, ok = parseSFTPID(*gid); !ok {
		return sftpOptions{}, errors.New("the group ID is not valid")
	}
	if *groups != "" {
		list := strings.Split(*groups, ",")
		if len(list) > maxSFTPGroups {
			return sftpOptions{}, fmt.Errorf("more than %d groups", maxSFTPGroups)
		}
		for _, g := range list {
			id, ok := parseSFTPID(g)
			if !ok {
				return sftpOptions{}, errors.New("a group ID is not valid")
			}
			o.groups = append(o.groups, id)
		}
	}
	if !validSFTPHome(*home) {
		return sftpOptions{}, errors.New("the home folder is not a clean absolute path")
	}
	o.home = *home
	return o, nil
}

// parseSFTPID reads a user or group ID: a decimal number below 2^32 - 1.
// The value 2^32 - 1 means "no change" to the kernel, so it is not valid.
func parseSFTPID(s string) (uint32, bool) {
	if s == "" || len(s) > 10 || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || n == 1<<32-1 {
		return 0, false
	}
	return uint32(n), true
}

// SFTPServer is the main function of the SFTP child of the guest agent:
// cmd/sandpit-init calls it when the program name is
// guestproto.SFTPServerName. args are the arguments after the program
// name. It returns the exit code.
func SFTPServer(args []string) int {
	return sftpMain(args, os.Stdin, os.Stdout, os.Stderr)
}

// sftpMain is SFTPServer with the files as arguments, for the tests.
func sftpMain(args []string, in, out *os.File, errOut io.Writer) int {
	o, err := parseSFTPArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: %v\n", guestproto.SFTPServerName, err)
		return 2
	}
	if err := sftpDropToUser(o); err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: %v\n", guestproto.SFTPServerName, err)
		return 1
	}
	dir := o.home
	if err := os.Chdir(dir); err != nil {
		dir = "/"
		if err := os.Chdir(dir); err != nil {
			_, _ = fmt.Fprintf(errOut, "%s: cannot go to the folder /\n", guestproto.SFTPServerName)
			return 1
		}
	}
	srv, err := sftp.NewServer(sftpStdio{in: in, out: out}, sftp.WithServerWorkingDirectory(dir))
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "%s: cannot start the SFTP server\n", guestproto.SFTPServerName)
		return 1
	}
	// The error can quote file names, so the message is fixed text.
	if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
		_, _ = fmt.Fprintf(errOut, "%s: the SFTP session ended with an error\n", guestproto.SFTPServerName)
		return 1
	}
	return 0
}

// sftpStdio is the connection of the SFTP server: stdin and stdout.
type sftpStdio struct {
	in, out *os.File
}

func (c sftpStdio) Read(p []byte) (int, error)  { return c.in.Read(p) }
func (c sftpStdio) Write(p []byte) (int, error) { return c.out.Write(p) }

func (c sftpStdio) Close() error {
	err := c.in.Close()
	if err2 := c.out.Close(); err == nil {
		err = err2
	}
	return err
}

// sftpDropToUser sets no_new_privs and changes the process to the user of
// o. A process that is not root must already have the IDs of o. After
// the change, it checks the IDs, and it checks that the process cannot
// become root again.
func sftpDropToUser(o sftpOptions) error {
	if err := setNoNewPrivs(); err != nil {
		return fmt.Errorf("cannot set no_new_privs: %w", err)
	}
	root := os.Geteuid() == 0
	if root {
		groups := make([]int, len(o.groups))
		for i, g := range o.groups {
			groups[i] = int(g)
		}
		// The order is important: after the change of the user, the
		// process cannot change its groups or its group.
		if err := syscall.Setgroups(groups); err != nil {
			return fmt.Errorf("cannot set the groups: %w", err)
		}
		if err := syscall.Setgid(int(o.gid)); err != nil {
			return fmt.Errorf("cannot set the group: %w", err)
		}
		if err := syscall.Setuid(int(o.uid)); err != nil {
			return fmt.Errorf("cannot set the user: %w", err)
		}
	}
	ruid, euid, suid := unix.Getresuid()
	rgid, egid, sgid := unix.Getresgid()
	if !allID(o.uid, ruid, euid, suid) || !allID(o.gid, rgid, egid, sgid) {
		return errors.New("the process does not have the IDs of the user")
	}
	if root {
		got, err := unix.Getgroups()
		if err != nil || !sameGroups(got, o.groups) {
			return errors.New("the process does not have the groups of the user")
		}
	}
	if o.uid != 0 {
		if err := syscall.Setuid(0); err == nil {
			return errors.New("the process can become root again")
		}
	}
	return nil
}

// setNoNewPrivs sets no_new_privs on each thread of the process. The
// kernel keeps the flag for each thread, and the Go runtime has more than
// one thread, so a prctl call sets the flag on one thread only.
// sandpit-init has no cgo, so syscall.AllThreadsSyscall sets the flag on
// all threads. A program with cgo (for example the tests with the race
// detector) cannot use AllThreadsSyscall: then only the calling thread
// gets the flag.
func setNoNewPrivs() error {
	_, _, errno := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0)
	switch errno {
	case 0:
		return nil
	case syscall.ENOTSUP:
		return unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
	}
	return errno
}

// allID tells if each of ids is want.
func allID(want uint32, ids ...int) bool {
	for _, id := range ids {
		if id < 0 || uint32(id) != want {
			return false
		}
	}
	return true
}

// sameGroups tells if got and want hold the same group IDs.
func sameGroups(got []int, want []uint32) bool {
	g := slices.Clone(got)
	w := make([]int, len(want))
	for i, id := range want {
		w[i] = int(id)
	}
	slices.Sort(g)
	slices.Sort(w)
	return slices.Equal(slices.Compact(g), slices.Compact(w))
}
