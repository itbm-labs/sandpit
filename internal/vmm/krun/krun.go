//go:build linux && cgo

package krun

/*
#cgo CFLAGS: -I${SRCDIR}/include -Wall
#cgo LDFLAGS: -ldl
#include <stdlib.h>
#include "shim.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// Lib is a loaded libkrun with its kernel library. A process keeps the
// libraries loaded until it stops.
type Lib struct {
	k *C.sk_lib
}

// Open loads the kernel library fw (libkrunfw.so.5), then libkrun lib
// (libkrun.so.1). Both paths must be absolute. Open never searches
// LD_LIBRARY_PATH or other folders.
func Open(lib, fw string) (*Lib, error) {
	if err := checkLibPath("libkrunfw", fw); err != nil {
		return nil, err
	}
	if err := checkLibPath("libkrun", lib); err != nil {
		return nil, err
	}
	cfw := C.CString(fw)
	defer C.free(unsafe.Pointer(cfw))
	clib := C.CString(lib)
	defer C.free(unsafe.Pointer(clib))
	errbuf := (*C.char)(C.calloc(1, C.SK_ERRLEN))
	defer C.free(unsafe.Pointer(errbuf))
	k := C.sk_open(cfw, clib, errbuf)
	if k == nil {
		return nil, errors.New(C.GoString(errbuf))
	}
	return &Lib{k: k}, nil
}

// kernelConsole is the name of the serial kernel console of this
// architecture.
func kernelConsole() string { return C.GoString(C.sk_kernel_console()) }

// handle identifies the loaded libkrun. Two Open calls for the same file
// give the same handle.
func (l *Lib) handle() uintptr { return uintptr(C.sk_handle(l.k)) }

var (
	logMu   sync.Mutex
	logDone = map[uintptr]bool{}
)

// InitLog sends the libkrun log to the file descriptor fd at the given
// level. fd is 2 (standard error) or a descriptor of MinFD or more, for
// example the write end of a pipe; libkrun gets a copy. The environment
// (RUST_LOG) cannot change the settings. libkrun allows one call for each
// process: a second call returns an error. Without a call, libkrun writes no
// log.
//
// The log can hold text from the guest, so the reader must limit its size.
func (l *Lib) InitLog(fd int, level LogLevel) error {
	if level > LogTrace {
		return fmt.Errorf("bad libkrun log level %d", level)
	}
	if fd != 2 && fd < vmspec.MinFD {
		return fmt.Errorf("bad file descriptor %d for the libkrun log", fd)
	}
	logMu.Lock()
	defer logMu.Unlock()
	h := l.handle()
	if logDone[h] {
		return errors.New("the libkrun log is already set up; libkrun allows this one time for each process")
	}
	target := fd
	if fd != 2 {
		// libkrun closes a descriptor of 3 or more when it is done.
		d, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, vmspec.MinFD)
		if err != nil {
			return fmt.Errorf("copy the libkrun log descriptor: %w", err)
		}
		target = d
	}
	// After an error, libkrun can own the copy, so it stays open.
	if rc := C.sk_init_log(l.k, C.int(target), C.uint32_t(level)); rc < 0 {
		return callError("krun_init_log", rc)
	}
	logDone[h] = true
	return nil
}

// Context is a libkrun context with the full VM configuration: the result
// of Configure. Call Start or Free one time. A Context is not safe for use
// by more than one goroutine at a time.
type Context struct {
	l    *Lib
	ctx  C.uint32_t
	init []byte
	done bool
}

// Configure checks vm and the host files, and makes all the libkrun calls
// for vm except krun_start_enter. It does not need KVM.
//
// A helper can call Configure before its jail, and Start after the jail.
// The jail then needs no access to the init binary.
func (l *Lib) Configure(vm *vmspec.VM) (*Context, error) {
	initData, err := prepare(vm)
	if err != nil {
		return nil, err
	}
	ctx, err := l.configure(vm, initData)
	if err != nil {
		unix.Munmap(initData)
		return nil, err
	}
	return &Context{l: l, ctx: ctx, init: initData}, nil
}

// Start starts the VM with krun_start_enter. It returns only on an error.
// When the VM runs, libkrun keeps the calling thread, and it calls exit()
// for the process when the guest powers off.
//
// Start locks the goroutine to its thread and does not unlock it. Call it on
// the main goroutine, on the thread that has the jail of the helper. After
// the call, libkrun owns the descriptors Net.FD and Console.FD.
func (c *Context) Start() error {
	if c.done {
		return errors.New("the libkrun context is already used")
	}
	c.done = true
	runtime.LockOSThread()
	// The init memory stays mapped: libkrun can still refer to it.
	rc := C.sk_start_enter(c.l.k, c.ctx)
	if rc < 0 {
		return callError("krun_start_enter", rc)
	}
	return errors.New("krun_start_enter returned with no error")
}

// Free frees the context without a start.
func (c *Context) Free() error {
	if c.done {
		return errors.New("the libkrun context is already used")
	}
	c.done = true
	rc := C.sk_free_ctx(c.l.k, c.ctx)
	unix.Munmap(c.init)
	c.init = nil
	if rc < 0 {
		return callError("krun_free_ctx", rc)
	}
	return nil
}

// Check calls Configure, then Free. It tells if libkrun accepts the
// description and if the host files are present.
func (l *Lib) Check(vm *vmspec.VM) error {
	c, err := l.Configure(vm)
	if err != nil {
		return err
	}
	return c.Free()
}

// Run calls Configure, then Start. It returns only on an error. Run locks
// the goroutine to its thread and does not unlock it.
func (l *Lib) Run(vm *vmspec.VM) error {
	runtime.LockOSThread()
	c, err := l.Configure(vm)
	if err != nil {
		return err
	}
	return c.Start()
}

// configure makes the libkrun calls in the order of the package
// documentation. On an error it frees the context.
func (l *Lib) configure(vm *vmspec.VM, initData []byte) (ctx C.uint32_t, err error) {
	rc := C.sk_create_ctx(l.k)
	if rc < 0 {
		return 0, callError("krun_create_ctx", rc)
	}
	ctx = C.uint32_t(rc)
	defer func() {
		if err != nil {
			C.sk_free_ctx(l.k, ctx)
		}
	}()
	var cs cstrings
	defer cs.free()
	var failed *C.char

	if rc := C.sk_set_vm_config(l.k, ctx, C.uint8_t(vm.CPUs), C.uint32_t(vm.MemoryMiB)); rc < 0 {
		return ctx, callError("krun_set_vm_config", rc)
	}
	if rc := C.sk_set_agent_vsock(l.k, ctx, C.uint32_t(vm.Agent.Port), cs.add(vm.Agent.Socket), &failed); rc < 0 {
		return ctx, callError(C.GoString(failed), rc)
	}
	if rc := C.sk_set_boot(l.k, ctx, cs.add(vm.BootDir), (*C.uint8_t)(unsafe.Pointer(&initData[0])), C.size_t(len(initData)), &failed); rc < 0 {
		return ctx, callError(C.GoString(failed), rc)
	}
	for _, d := range vm.Disks {
		if rc := C.sk_add_disk(l.k, ctx, cs.add(d.ID), cs.add(d.Path), C.bool(d.ReadOnly)); rc < 0 {
			return ctx, fmt.Errorf("disk %s: %w", d.ID, callError("krun_add_disk3", rc))
		}
	}
	for _, s := range vm.Shares {
		if rc := C.sk_add_share(l.k, ctx, cs.add(s.Tag), cs.add(s.Path), C.bool(s.ReadOnly)); rc < 0 {
			return ctx, fmt.Errorf("share %s: %w", s.Tag, callError("krun_add_virtiofs4", rc))
		}
	}
	if n := vm.Net; n != nil {
		var mac [6]C.uint8_t
		for i, b := range n.HardwareAddr() {
			mac[i] = C.uint8_t(b)
		}
		fd, path := C.int(-1), (*C.char)(nil)
		if n.FD != 0 {
			fd = C.int(n.FD)
		} else {
			path = cs.add(n.Path)
		}
		if rc := C.sk_add_net(l.k, ctx, path, fd, &mac[0]); rc < 0 {
			return ctx, callError("krun_add_net_unixgram", rc)
		}
	}
	console := C.int(-1)
	if vm.Console.FD != 0 {
		console = C.int(vm.Console.FD)
	}
	if rc := C.sk_set_console(l.k, ctx, console, &failed); rc < 0 {
		return ctx, callError(C.GoString(failed), rc)
	}
	return ctx, nil
}

// prepare checks the description and the host files, and maps the init
// binary. The mapping is private and read-only, so the page cache holds
// one copy of the binary for all VMs.
func prepare(vm *vmspec.VM) ([]byte, error) {
	if err := checkVM(vm); err != nil {
		return nil, err
	}
	if err := checkDir("boot_dir", vm.BootDir); err != nil {
		return nil, err
	}
	// vmspec refuses one path for two disks. A link can still give two
	// paths for one file, so compare the files too.
	disks := make(map[[2]uint64]string, len(vm.Disks))
	for _, d := range vm.Disks {
		id, err := checkDisk(d)
		if err != nil {
			return nil, err
		}
		if other, ok := disks[id]; ok {
			return nil, fmt.Errorf("disk %s: %s is the same file as disk %s", d.ID, d.Path, other)
		}
		disks[id] = d.ID
	}
	for _, s := range vm.Shares {
		if err := checkDir("share "+s.Tag, s.Path); err != nil {
			return nil, err
		}
	}
	if err := checkAgentSocket(vm.Agent.Socket); err != nil {
		return nil, err
	}
	if vm.Net != nil {
		if err := checkNet(vm.Net); err != nil {
			return nil, err
		}
	}
	if vm.Console.FD != 0 {
		fl, err := unix.FcntlInt(uintptr(vm.Console.FD), unix.F_GETFL, 0)
		if err != nil {
			return nil, fmt.Errorf("console descriptor %d: %w", vm.Console.FD, err)
		}
		if mode := fl & unix.O_ACCMODE; mode != unix.O_WRONLY && mode != unix.O_RDWR {
			return nil, fmt.Errorf("console descriptor %d is not open for writing", vm.Console.FD)
		}
	}
	return mapInit(vm.InitPath)
}

func mapInit(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the init binary: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("open the init binary: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the init binary %s is not a regular file", path)
	}
	if fi.Size() == 0 || fi.Size() > MaxInitBytes {
		return nil, fmt.Errorf("the init binary %s has %d bytes; give 1 to %d bytes", path, fi.Size(), MaxInitBytes)
	}
	data, err := unix.Mmap(int(f.Fd()), 0, int(fi.Size()), unix.PROT_READ, unix.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("map the init binary %s: %w", path, err)
	}
	return data, nil
}

func checkDir(what, path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s: %s is not a folder", what, path)
	}
	return nil
}

// checkDisk checks the image file of d, and returns the device and inode
// numbers of the file.
func checkDisk(d vmspec.Disk) ([2]uint64, error) {
	fi, err := os.Stat(d.Path)
	if err != nil {
		return [2]uint64{}, fmt.Errorf("disk %s: %w", d.ID, err)
	}
	if !fi.Mode().IsRegular() {
		return [2]uint64{}, fmt.Errorf("disk %s: %s is not a regular file", d.ID, d.Path)
	}
	if !d.ReadOnly {
		if err := unix.Access(d.Path, unix.W_OK); err != nil {
			return [2]uint64{}, fmt.Errorf("disk %s: cannot write %s: %w", d.ID, d.Path, err)
		}
	}
	st := fi.Sys().(*syscall.Stat_t)
	return [2]uint64{uint64(st.Dev), uint64(st.Ino)}, nil
}

// checkAgentSocket makes sure that libkrun can make the socket: libkrun
// refuses a path that exists.
func checkAgentSocket(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("the agent socket %s exists; remove it before the VM starts", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("agent socket: %w", err)
	}
	return checkDir("the folder of the agent socket", filepath.Dir(path))
}

func checkNet(n *vmspec.Net) error {
	if n.FD == 0 {
		fi, err := os.Lstat(n.Path)
		if err != nil {
			return fmt.Errorf("network socket: %w", err)
		}
		if fi.Mode().Type() != os.ModeSocket {
			return fmt.Errorf("network socket: %s is not a socket", n.Path)
		}
		return nil
	}
	domain, err := unix.GetsockoptInt(n.FD, unix.SOL_SOCKET, unix.SO_DOMAIN)
	if err != nil {
		return fmt.Errorf("network descriptor %d: %w", n.FD, err)
	}
	typ, err := unix.GetsockoptInt(n.FD, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil {
		return fmt.Errorf("network descriptor %d: %w", n.FD, err)
	}
	if domain != unix.AF_UNIX || typ != unix.SOCK_DGRAM {
		return fmt.Errorf("network descriptor %d is not a SOCK_DGRAM Unix socket", n.FD)
	}
	return nil
}

// callError makes the error of a failed libkrun call. libkrun returns a
// negative error number.
func callError(fn string, rc C.int32_t) error {
	if fn == "" {
		fn = "libkrun"
	}
	return fmt.Errorf("%s: %w", fn, syscall.Errno(-rc))
}

// cstrings holds C copies of Go strings until free. libkrun copies each
// string that it keeps.
type cstrings []unsafe.Pointer

func (c *cstrings) add(s string) *C.char {
	p := C.CString(s)
	*c = append(*c, unsafe.Pointer(p))
	return p
}

func (c *cstrings) free() {
	for _, p := range *c {
		C.free(p)
	}
	*c = nil
}
