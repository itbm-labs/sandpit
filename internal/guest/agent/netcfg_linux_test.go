package agent

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// inNewNetNS runs fn on a locked thread in a new network namespace. The
// thread ends after fn, so the namespace never leaks to other goroutines.
func inNewNetNS(t *testing.T, fn func() error) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("a network namespace needs root")
	}
	errc := make(chan error, 1)
	onOtherThread(func() {
		// No UnlockOSThread: the thread ends with the goroutine.
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			errc <- errSkip{fmt.Errorf("no network namespace: %w", err)}
			return
		}
		errc <- fn()
	})
	err := <-errc
	var skip errSkip
	if errors.As(err, &skip) {
		t.Skipf("skip: %v", skip.err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

type errSkip struct{ err error }

// onOtherThread runs fn in a new goroutine on a locked thread that is not
// the main thread, and does not wait for it. fn must not unlock the
// thread, so that the thread ends with the goroutine.
//
// The Go runtime does not end the main thread when a locked goroutine on
// it ends: it keeps the thread. The main thread is the thread group
// leader, and /proc/net and /proc/self show its namespaces. A network
// namespace made on the main thread therefore changes /proc/net/tcp for
// the other tests of the package, for example TestLookupPortReal.
func onOtherThread(fn func()) {
	go func() {
		runtime.LockOSThread()
		if unix.Gettid() != unix.Getpid() {
			fn()
			return
		}
		// This goroutine has the main thread. It keeps the thread locked
		// while a second goroutine runs fn, so the second goroutine gets
		// another thread. The main thread does not change, so it can
		// unlock after that.
		done := make(chan struct{})
		go func() {
			defer close(done)
			runtime.LockOSThread()
			fn()
		}()
		<-done
		runtime.UnlockOSThread()
	}()
}

func (e errSkip) Error() string { return e.err.Error() }

// addTestLink makes a network link with a MAC address: a dummy link, or
// one end of a veth pair when the kernel has no dummy links.
func addTestLink(name string, mac net.HardwareAddr) error {
	nl, err := dialNetlink()
	if err != nil {
		return err
	}
	defer nl.close()
	link := func(kind string, data []byte) error {
		msg := make([]byte, unix.SizeofIfInfomsg)
		msg = appendAttr(msg, unix.IFLA_IFNAME, append([]byte(name), 0))
		msg = appendAttr(msg, unix.IFLA_ADDRESS, mac)
		info := appendAttr(nil, unix.IFLA_INFO_KIND, []byte(kind))
		if data != nil {
			info = appendAttr(info, unix.IFLA_INFO_DATA, data)
		}
		msg = appendAttr(msg, unix.IFLA_LINKINFO, info)
		return nl.request(unix.RTM_NEWLINK, unix.NLM_F_CREATE|unix.NLM_F_EXCL, msg)
	}
	dummyErr := link("dummy", nil)
	if dummyErr == nil {
		return nil
	}
	peer := make([]byte, unix.SizeofIfInfomsg)
	peer = appendAttr(peer, unix.IFLA_IFNAME, []byte("peer0\x00"))
	const vethInfoPeer = 1
	if err := link("veth", appendAttr(nil, vethInfoPeer, peer)); err != nil {
		return fmt.Errorf("no dummy link (%v) and no veth link (%v)", dummyErr, err)
	}
	return nil
}

// configureNet sets lo and the card up, with the address, the MTU and the
// default route. It finds the card by its MAC address or by the name eth0.
func TestConfigureNet(t *testing.T) {
	mac := net.HardwareAddr{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xde}
	inNewNetNS(t, func() error {
		if err := addTestLink("eth0", mac); err != nil {
			return errSkip{err}
		}
		n := guestproto.NetConfig{MAC: mac.String(), Address: "192.168.127.2/30", Gateway: "192.168.127.1", MTU: 1400}
		if err := configureNet(n); err != nil {
			return err
		}
		if err := checkNet(1400); err != nil {
			return err
		}
		// A second run, by name, replaces the address and the route.
		n.MAC, n.MTU = "", 1300
		if err := configureNet(n); err != nil {
			return err
		}
		if err := checkNet(1300); err != nil {
			return err
		}
		n.MAC = "02:00:00:00:00:01"
		if err := configureNet(n); err == nil || !strings.Contains(err.Error(), "no network card has the MAC address") {
			return errors.New("no error for a missing MAC address: " + errString(err))
		}
		// With no address, only lo is set up.
		return configureNet(guestproto.NetConfig{})
	})
}

func errString(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

func checkNet(mtu int) error {
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		return err
	}
	if lo.Flags&net.FlagUp == 0 {
		return errors.New("lo is not up")
	}
	ifc, err := net.InterfaceByName("eth0")
	if err != nil {
		return err
	}
	if ifc.Flags&net.FlagUp == 0 || ifc.MTU != mtu {
		return errors.New("eth0 is not up with the MTU: " + ifc.Flags.String())
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return err
	}
	if len(addrs) != 1 || addrs[0].String() != "192.168.127.2/30" {
		return errors.New("bad addresses")
	}
	// The default route: destination 0, gateway 192.168.127.1, as
	// little-endian hex.
	data, err := os.ReadFile("/proc/thread-self/net/route")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) > 7 && f[0] == "eth0" && f[1] == "00000000" && f[2] == "017FA8C0" && f[7] == "00000000" {
			return nil
		}
	}
	return errors.New("no default route:\n" + string(data))
}
