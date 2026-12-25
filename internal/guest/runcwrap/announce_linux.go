package runcwrap

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

// The announcement of a container to its neighbours.
//
// Docker Engine gives a container a new random link (MAC) address at each
// start, but often the same IP address. The other hosts on the Docker
// network then have an old entry in their neighbour table. Docker Engine
// sends gratuitous ARP requests for the new address, and Linux uses them.
// The netstack of gVisor ignores them, because it answers only a request
// for one of its own addresses, and it does not let an ARP reply change a
// known link address (pkg/tcpip/network/arp and
// pkg/tcpip/stack/neighbor_entry.go). Thus a connection to a container
// that started again hung for 20 to 30 seconds, until the old entry
// expired.
//
// But netstack changes an old entry when it gets an ARP request for its
// own address: the request has the IP address and the link address of the
// sender. Thus the new container sends one empty UDP datagram to each
// neighbour. The neighbour table of a new container is empty, so its
// kernel first sends an ARP request to the neighbour. For IPv6, the
// neighbour solicitation does the same. The datagram goes to the discard
// port, and nothing answers it.
//
// The neighbours are the sandbox itself, which has the gateway address of
// each Docker network, and the containers on the same networks.

const (
	// discardPort is the UDP port of the datagrams.
	discardPort = 9
	// maxNetns is the largest number of network namespaces that announce
	// examines, and maxNeighbours the largest number of datagrams.
	maxNetns      = 512
	maxNeighbours = 1024
	// announceTime limits the time of the examination of the network
	// namespaces, because the start of the container waits for it.
	announceTime = 2 * time.Second
)

// announce sends a datagram from the container with the init process pid to
// each of its neighbours. netnsDir is the folder where dockerd keeps the
// network namespaces.
func announce(pid int, netnsDir string) error {
	ns := fmt.Sprintf("/proc/%d/ns/net", pid)
	own, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	theirs, err := os.Readlink(ns)
	if err != nil {
		return err
	}
	if own == theirs {
		return nil // the container uses the network of the sandbox
	}
	nets, err := prefixes(ns)
	if err != nil {
		return err
	}
	if len(nets) == 0 {
		return nil // no network, or the Docker Engine adds it later
	}
	addrs, err := prefixes("")
	if err != nil {
		return err
	}
	deadline := time.Now().Add(announceTime)
	peers, err := readNames(netnsDir, maxNetns)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, name := range peers {
		if time.Now().After(deadline) {
			err = fmt.Errorf("the examination of %d networks takes too long", len(peers))
			break
		}
		// A container can stop at any time, so an error is usual here.
		if a, err := prefixes(filepath.Join(netnsDir, name)); err == nil {
			addrs = append(addrs, a...)
		}
	}
	to := neighbours(nets, addrs)
	if serr := inNetns(ns, func() error { return sendEmpty(to) }); serr != nil {
		return serr
	}
	return err
}

// neighbours returns the addresses of addrs that are on one of the
// networks nets, and that are not the own address of nets.
func neighbours(nets, addrs []netip.Prefix) []netip.Addr {
	seen := map[netip.Addr]bool{}
	for _, n := range nets {
		seen[n.Addr()] = true
	}
	var out []netip.Addr
	for _, a := range addrs {
		if seen[a.Addr()] || len(out) >= maxNeighbours {
			continue
		}
		for _, n := range nets {
			if n.Contains(a.Addr()) {
				seen[a.Addr()] = true
				out = append(out, a.Addr())
				break
			}
		}
	}
	return out
}

// readNames returns the names in the folder dir, at most limit.
func readNames(dir string, limit int) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, _ := f.Readdirnames(limit)
	return names, nil
}

// prefixes returns the addresses of the interfaces of the network
// namespace at path, with their networks. An empty path is the namespace
// of this process. It ignores loopback and link-local addresses.
func prefixes(path string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	err := inNetns(path, func() error {
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return err
		}
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			ip := p.Addr().Unmap()
			if ip.IsLoopback() || ip.IsLinkLocalUnicast() || !ip.IsValid() {
				continue
			}
			out = append(out, netip.PrefixFrom(ip, p.Bits()))
		}
		return nil
	})
	return out, err
}

// inNetns runs fn in the network namespace at path. An empty path is the
// namespace of this process.
func inNetns(path string, fn func() error) error {
	if path == "" {
		return fn()
	}
	done := make(chan error, 1)
	go func() {
		// The thread changes its namespace, so no other goroutine must use
		// it again. The Go runtime ends a locked thread with its
		// goroutine.
		runtime.LockOSThread()
		done <- func() error {
			fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
			if err != nil {
				return &os.PathError{Op: "open", Path: path, Err: err}
			}
			defer unix.Close(fd)
			if err := unix.Setns(fd, unix.CLONE_NEWNET); err != nil {
				return fmt.Errorf("enter the network namespace %s: %w", path, err)
			}
			return fn()
		}()
	}()
	return <-done
}

// sendEmpty sends one empty UDP datagram to each address. An error for one
// address does not stop the others.
func sendEmpty(to []netip.Addr) error {
	var first error
	fds := map[int]int{} // by address family
	defer func() {
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
	}()
	for _, a := range to {
		family := unix.AF_INET6
		var sa unix.Sockaddr = &unix.SockaddrInet6{Port: discardPort, Addr: a.As16()}
		if a.Is4() {
			family = unix.AF_INET
			sa = &unix.SockaddrInet4{Port: discardPort, Addr: a.As4()}
		}
		fd, ok := fds[family]
		if !ok {
			var err error
			if fd, err = unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0); err != nil {
				return fmt.Errorf("make a UDP socket: %w", err)
			}
			fds[family] = fd
		}
		if err := unix.Sendto(fd, nil, 0, sa); err != nil && first == nil {
			first = fmt.Errorf("send to %s: %w", a, err)
		}
	}
	return first
}
