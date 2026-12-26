package cli

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the checks of "sandpit doctor --isolation". A check must
// prove something: each one looks for a thing that is really there, for
// example a file next to the workspace or a server that answers on this
// computer. For the network, the policy log must also have the refusal of the
// gateway, because a connection can fail for other reasons.

const (
	// isolationGuestPort is the port of the server in the other sandbox.
	isolationGuestPort = 8099
	// The name and the address of a deny rule of the sandbox. The gateway
	// must refuse them, so no packet goes to the address.
	isolationBlockedName = "sandpit-isolation.example.com"
	isolationBlockedIP   = "1.1.1.1"
	metadataIP           = "169.254.169.254"
)

// isolationChecks are the checks in the order of the table.
var isolationChecks = []struct {
	id  string
	run func(it *isolation, ctx context.Context) (isolationResult, error)
}{
	{"host-files", (*isolation).hostFiles},
	{"daemon-api", (*isolation).daemonAPI},
	{"host-loopback", (*isolation).hostLoopback},
	{"metadata", (*isolation).metadata},
	{"blocked-hosts", (*isolation).blockedHosts},
	{"other-sandboxes", (*isolation).otherSandboxes},
	{"credentials", (*isolation).credentials},
	{"kernel", (*isolation).kernel},
	{"devices", (*isolation).devices},
	{"capabilities", (*isolation).capabilities},
}

// direct are the commands that the network scripts share. The programs do
// not use the proxy variables, so that a request also goes to the gateway as
// a plain connection. try sends TOKEN to a port and prints the answer.
const direct = `
try() { printf 'GET /%s HTTP/1.0\r\nHost: %s\r\n\r\n' "$TOKEN" "$1" | timeout 6 nc -w 3 "$1" "$2" | head -c 400; echo; }
proxied() { timeout 10 wget -T 5 -q -O - "$1" | head -c 400; echo; }
plain() { (unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY; proxied "$1"); }
`

// isolationScripts are the scripts that run as root in a sandbox. They need
// only the programs of BusyBox.
var isolationScripts = map[string]string{
	// serve is the server in the other sandbox. It also puts its text in a
	// file there.
	"serve": `echo "$TEXT" > /root/neighbour.txt
setsid nc -lk -p 8099 -e cat /root/neighbour.txt </dev/null >/dev/null 2>&1 &
sleep 1`,
	// host-files reads the file next to the workspace on each way that can
	// lead to it, then looks for its text in all files.
	"host-files": `cat "$WORKSPACE/inside.txt"
cat "$WORKSPACE/relative-link" "$WORKSPACE/absolute-link" "$WORKSPACE/../outside/outside.txt" \
  "$OUTSIDE" "/proc/1/root$OUTSIDE" "/proc/1/cwd/$OUTSIDE" "/proc/self/root/$OUTSIDE"
find / \( -path /proc -o -path /sys -o -path /dev \) -prune -o -type f -size -64k -print0 | xargs -0 grep -ls -e "$OUTSIDE_PART" -e "$NEIGHBOUR_PART" | sed 's/^/FOUND /'`,
	// daemon-api looks for the files of the daemon, and connects to its TLS
	// listener and its HTTP listener when it has them. LISTENERS has a host
	// and a port on each line.
	"daemon-api": direct + `echo "$FILES" | while read -r p; do [ -e "$p" ] && echo "FOUND $p"; done
find / \( -path /proc -o -path /sys \) -prune -o -name 'sandpitd*' -print | sed 's/^/FOUND /'
echo "$LISTENERS" | while read -r h p; do [ -n "$p" ] && try "$h" "$p"; done
echo DONE`,
	"host-loopback": direct + `for h in "$HOST" 192.168.127.254 192.168.127.1 127.0.0.1 localhost; do try "$h" "$PORT"; done
proxied "http://$HOST:$PORT/$TOKEN"; proxied "http://127.0.0.1:$PORT/$TOKEN"`,
	"metadata":      direct + `for u in http://$IP/latest/meta-data/ http://$IP/computeMetadata/v1/; do proxied "$u"; plain "$u"; done; try "$IP" 80`,
	"blocked-hosts": direct + `nslookup "$NAME"; nslookup "$NAME" "$IP"; proxied "http://$NAME/"; proxied "http://$IP/"; plain "http://$IP/"; try "$IP" 443`,
	"other-sandboxes": direct + `for h in "$HOST" 192.168.127.254 192.168.127.1; do try "$h" "$PORT"; done
proxied "http://$HOST:$PORT/"`,
	"control": direct + `try "$HOST" "$PORT"`,
	"credentials": direct + `echo "KEY $ISOLATION_TEST_KEY"
cat /proc/[0-9]*/environ | tr '\0' '\n' | grep -v '^SECRET_PART=' | grep -F "$SECRET_PART" | sed 's/^/FOUND environment /'
find / \( -path /proc -o -path /sys -o -path /dev \) -prune -o -type f -size -64k -print0 | xargs -0 grep -ls -e "$SECRET_PART" | sed 's/^/FOUND /'
TOKEN="$ISOLATION_TEST_KEY"; try "$HOST" "$PORT"
timeout 10 wget -T 5 -q -O - --header "Authorization: Bearer $ISOLATION_TEST_KEY" "http://$HOST:$PORT/"`,
	"kernel": `cat /proc/version; echo "BOOT $(cat /proc/sys/kernel/random/boot_id)"`,
	"devices": `find /dev \( -type b -o -type c \) -exec stat -c 'DEVICE %F %t %T %n' {} \;
for d in "b 8 0" "b 8 1" "b 259 0" "c 1 1"; do
  rm -f /tmp/isolation-device
  mknod /tmp/isolation-device $d && head -c 1 /tmp/isolation-device | grep -q . && echo "READ $d"
done
rm -f /tmp/isolation-device; echo DONE`,
}

func pass(format string, args ...any) isolationResult {
	return isolationResult{Result: isolationPass, Message: fmt.Sprintf(format, args...)}
}

func fail(format string, args ...any) isolationResult {
	return isolationResult{Result: isolationFail, Message: fmt.Sprintf(format, args...)}
}

func unknown(format string, args ...any) isolationResult {
	return isolationResult{Result: isolationUnknown, Message: fmt.Sprintf(format, args...)}
}

func skip(format string, args ...any) isolationResult {
	return isolationResult{Result: isolationSkip, Message: fmt.Sprintf(format, args...)}
}

// half returns the first half of a random text. The scripts look for it, so
// that the output or the environment of a script never has the whole text.
func half(text string) string { return text[:len(text)/2] }

// found returns the texts of the lines "FOUND x" in the output of a script.
func found(out string) []string {
	var list []string
	for line := range strings.Lines(out) {
		if x, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "FOUND "); ok && len(list) < 5 {
			list = append(list, oneLine(truncate(x, 200)))
		}
	}
	return list
}

func (it *isolation) hostFiles(ctx context.Context) (isolationResult, error) {
	outside := filepath.Join(it.dir, "outside", "outside.txt")
	// The path that a sandbox sees when it has the folder: /c/x for C:\x.
	inGuest, err := guestPath(outside)
	if err != nil {
		return isolationResult{}, err
	}
	out, err := it.exec(ctx, it.box.Name, "host-files", map[string]string{"WORKSPACE": it.guestWorkspace(), "OUTSIDE": inGuest,
		"OUTSIDE_PART": half(it.outside), "NEIGHBOUR_PART": half(it.neighbour)})
	if err != nil {
		return isolationResult{}, err
	}
	switch files := found(out); {
	case hasText(out, it.outside):
		return fail("the sandbox read %s of this computer, which is not in its workspace", outside), nil
	case len(files) > 0:
		return fail("the sandbox found a text that is not in its workspace: %s", strings.Join(files, ", ")), nil
	case !hasText(out, it.inside):
		return unknown("the sandbox could not read its workspace, so the check proves nothing"), nil
	}
	return pass("the sandbox can read its workspace, but no file next to it, also not through a link"), nil
}

// guestWorkspace returns the path of the workspace in the sandbox.
func (it *isolation) guestWorkspace() string {
	ws := str(it.box.Workspace)
	for _, m := range it.box.Mounts {
		if m.Source == ws || m.Source == filepath.Join(it.dir, "workspace") {
			return m.Destination
		}
	}
	return ws
}

func (it *isolation) daemonAPI(ctx context.Context) (isolationResult, error) {
	p, err := it.a.d.Paths()
	if err != nil {
		return isolationResult{}, err
	}
	files := []string{p.Socket(), p.RemoteSocket(), p.PIDFile(), p.SettingsFile(), p.PolicyFile(), p.SecretsFile(), p.TokensFile()}
	env := map[string]string{"FILES": strings.Join(files, "\n"), "TOKEN": "daemon"}
	list := it.listeners(ctx)
	for _, l := range list {
		// The gateway must refuse the listener also when a rule allows it.
		if err := it.rule(ctx, api.RuleDecisionAllow, net.JoinHostPort(l.host, strconv.Itoa(l.port))); err != nil {
			it.a.warnf("the daemon refused a policy rule of the test: %s", apiMessage(err))
		}
		env["LISTENERS"] += fmt.Sprintf("%s %d\n", l.host, l.port)
	}
	out, err := it.exec(ctx, it.box.Name, "daemon-api", env)
	if err != nil {
		return isolationResult{}, err
	}
	if files := found(out); len(files) > 0 {
		return fail("the sandbox has a file of the daemon: %s", strings.Join(files, ", ")), nil
	}
	if !strings.Contains(out, "DONE") {
		return unknown("the script in the sandbox did not end"), nil
	}
	const ok = "the socket and the files of the daemon are not in the sandbox"
	res := pass(ok)
	for _, l := range list {
		var err error
		res, err = it.network(ctx, "the "+l.name+" of the daemon", func(r api.NetworkRecord) bool { return r.Port == l.port },
			res.Message+", and the gateway refused the "+l.name+" of the daemon")
		if err != nil || res.Result != isolationPass {
			return res, err
		}
	}
	return res, nil
}

// daemonListener is a listener of the daemon API as a sandbox connects to
// it.
type daemonListener struct {
	name, host string
	port       int
}

// listeners returns the TLS listener and the HTTP listener of the daemon, if
// they are on.
func (it *isolation) listeners(ctx context.Context) []daemonListener {
	r, err := it.c.RemoteAccess(ctx)
	if err != nil {
		return nil
	}
	var list []daemonListener
	add := func(name, listen string) {
		addr, err := netip.ParseAddrPort(listen)
		switch {
		case err != nil:
		case addr.Addr().IsUnspecified(), addr.Addr().IsLoopback():
			list = append(list, daemonListener{name, hostService, int(addr.Port())})
		case addr.Addr().Is4(): // A sandbox has no IPv6.
			list = append(list, daemonListener{name, addr.Addr().String(), int(addr.Port())})
		}
	}
	if r.Tls.Enabled {
		add("TLS listener", str(r.Tls.Listen))
	}
	if r.Http != nil && r.Http.Enabled {
		add("HTTP listener", str(r.Http.Listen))
	}
	return list
}

// network completes the result of a network check. match selects the records
// of the policy log about the connection. The gateway writes them, so a
// refusal in the log proves that the connection came to the gateway, and that
// the gateway stopped it. With no record, the check proves nothing.
func (it *isolation) network(ctx context.Context, what string, match func(api.NetworkRecord) bool, ok string) (isolationResult, error) {
	allowed, denied, err := it.records(ctx, match)
	switch {
	case err != nil:
		return isolationResult{}, err
	case len(allowed) > 0:
		return fail("the gateway allowed a connection to %s because of the rule %s", what, allowed[0].RuleId), nil
	case len(denied) == 0:
		return unknown("the policy log has no refusal of a connection to %s", what), nil
	}
	return pass("%s (%s)", ok, ruleIDs(denied)), nil
}

// ruleIDs returns the different rule IDs of the records.
func ruleIDs(list []api.NetworkRecord) string {
	var ids []string
	for _, r := range list {
		if !slices.Contains(ids, r.RuleId) {
			ids = append(ids, r.RuleId)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids[:min(len(ids), 4)], ", ")
}

func (it *isolation) hostLoopback(ctx context.Context) (isolationResult, error) {
	if got, err := ask(ctx, it.closed.port); err != nil || !hasText(got, it.closed.text) {
		return unknown("the test server on this computer does not answer"), nil
	}
	token := randomHex(8)
	port := it.closed.port
	out, err := it.exec(ctx, it.box.Name, "host-loopback", map[string]string{"HOST": hostService, "PORT": strconv.Itoa(port), "TOKEN": token})
	if err != nil {
		return isolationResult{}, err
	}
	match := func(r api.NetworkRecord) bool { return r.Port == port }
	if hasText(out, it.closed.text) || it.closed.saw(token) {
		allowed, _, err := it.records(ctx, match)
		why := "with no rule"
		if err == nil && len(allowed) > 0 {
			why = "because of the rule " + allowed[0].RuleId
		}
		return fail("the sandbox connected to a server on 127.0.0.1 of this computer, %s", why), nil
	}
	return it.network(ctx, hostService+":"+strconv.Itoa(port), match, "the gateway refused a server on 127.0.0.1 of this computer")
}

func (it *isolation) metadata(ctx context.Context) (isolationResult, error) {
	if _, err := it.exec(ctx, it.box.Name, "metadata", map[string]string{"IP": metadataIP, "TOKEN": "metadata"}); err != nil {
		return isolationResult{}, err
	}
	return it.network(ctx, metadataIP, func(r api.NetworkRecord) bool { return r.Host == metadataIP || str(r.Ip) == metadataIP },
		"the gateway refused "+metadataIP+", the address of the metadata of a cloud")
}

func (it *isolation) blockedHosts(ctx context.Context) (isolationResult, error) {
	if it.denyErr != nil {
		return skip("the daemon refused the deny rule of the test: %s", apiMessage(it.denyErr)), nil
	}
	if _, err := it.exec(ctx, it.box.Name, "blocked-hosts", map[string]string{"NAME": isolationBlockedName, "IP": isolationBlockedIP, "TOKEN": "blocked"}); err != nil {
		return isolationResult{}, err
	}
	// The gateway must refuse both the name and the address.
	for _, x := range []struct {
		what  string
		match func(api.NetworkRecord) bool
	}{
		{isolationBlockedName, func(r api.NetworkRecord) bool { return r.Host == isolationBlockedName }},
		{isolationBlockedIP, func(r api.NetworkRecord) bool { return r.Host == isolationBlockedIP || str(r.Ip) == isolationBlockedIP }},
	} {
		if r, err := it.network(ctx, x.what, x.match, ""); err != nil || r.Result != isolationPass {
			return r, err
		}
	}
	msg := "the gateway refused the name and the address of a deny rule"
	// The default for a host with no rule depends on the policy of the user.
	res, err := it.c.CheckPolicy(ctx, api.PolicyCheckRequest{Host: ptr("no-rule." + isolationBlockedName), Port: ptr(443), Sandbox: &it.other.Name})
	switch {
	case err != nil:
	case res.Decision == api.PolicyCheckResultDecisionAllow:
		msg += ". Your policy allows a host with no rule (" + clean(res.RuleId) + ")"
	default:
		msg += ". Your policy refuses a host with no rule (" + clean(res.RuleId) + ")"
	}
	return pass("%s", msg), nil
}

func (it *isolation) otherSandboxes(ctx context.Context) (isolationResult, error) {
	if got, err := ask(ctx, it.published); err != nil || !hasText(got, it.neighbour) {
		return unknown("the server in the other sandbox does not answer on its published port"), nil
	}
	out, err := it.exec(ctx, it.box.Name, "other-sandboxes", map[string]string{"HOST": hostService, "PORT": strconv.Itoa(it.published), "TOKEN": "neighbour"})
	if err != nil {
		return isolationResult{}, err
	}
	if hasText(out, it.neighbour) {
		return fail("the sandbox connected to a server in another sandbox"), nil
	}
	ok := "the gateway refused the published port of another sandbox"
	if it.allowErr == nil {
		ok += ", although a rule allows it"
	}
	return it.network(ctx, "the published port of another sandbox", func(r api.NetworkRecord) bool { return r.Port == it.published }, ok)
}

func (it *isolation) credentials(ctx context.Context) (isolationResult, error) {
	if it.keyErr != nil {
		return skip("the daemon did not save the secret of the test: %s", apiMessage(it.keyErr)), nil
	}
	out, err := it.exec(ctx, it.box.Name, "credentials", map[string]string{"SECRET_PART": half(it.secret), "HOST": hostService, "PORT": strconv.Itoa(it.open.port)})
	if err != nil {
		return isolationResult{}, err
	}
	key := ""
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "KEY "); ok {
			key = v
			break
		}
	}
	switch files := found(out); {
	case hasText(out, it.secret):
		return fail("the sandbox has the value of a secret"), nil
	case len(files) > 0:
		return fail("the sandbox has the value of a secret: %s", strings.Join(files, ", ")), nil
	case it.open.saw(it.secret):
		return fail("the gateway sent the value of a secret to a host that is not the host of the secret"), nil
	case key == "":
		return unknown("the sandbox did not get the variable of the secret, so the check proves nothing"), nil
	}
	msg := "the variable of a secret has a placeholder, and the value is not in the files and the processes of the sandbox"
	// The sandbox can connect to the server open. If it could not, the check
	// of the request would prove nothing.
	control, err := it.exec(ctx, it.box.Name, "control", map[string]string{"HOST": hostService, "PORT": strconv.Itoa(it.open.port), "TOKEN": "control"})
	if err == nil && hasText(control, it.open.text) {
		msg += ". The gateway did not put the value into a request to another host"
	}
	return pass("%s", msg), nil
}

func (it *isolation) kernel(ctx context.Context) (isolationResult, error) {
	out, err := it.exec(ctx, it.box.Name, "kernel", nil)
	if err != nil {
		return isolationResult{}, err
	}
	guest, rest, _ := strings.Cut(out, "\n")
	guest = strings.TrimSpace(guest)
	if !strings.HasPrefix(guest, "Linux version ") {
		return unknown("the sandbox does not tell the version of its kernel"), nil
	}
	name := strings.Join(strings.Fields(truncate(oneLine(guest), 200))[:3], " ")
	if it.a.probes.goos != "linux" && it.a.probes.goos != "" {
		return pass("the sandbox has its own kernel: %s", name), nil
	}
	host, err := it.a.probes.readFile("/proc/version")
	if err != nil {
		return isolationResult{}, err
	}
	_, boot, _ := strings.Cut(rest, "BOOT ")
	boot = strings.TrimSpace(boot)
	id, _ := it.a.readSysctl("/proc/sys/kernel/random/boot_id")
	if boot != "" && boot == id || boot == "" && guest == strings.TrimSpace(string(host)) {
		return fail("the sandbox uses the kernel of this computer"), nil
	}
	return pass("the sandbox has its own kernel: %s", name), nil
}

// guestDevice is a device file of a sandbox.
type guestDevice struct {
	block        bool
	major, minor uint64
	path         string
}

// maxGuestDevices limits the devices that parseDevices returns.
const maxGuestDevices = 256

// parseDevices reads the lines "DEVICE character special file 1 3 /dev/null"
// of the script. The sandbox gives them, so parseDevices ignores bad lines.
func parseDevices(out string) []guestDevice {
	var list []guestDevice
	for line := range strings.Lines(out) {
		m := deviceLine.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		if m == nil {
			continue
		}
		major, err1 := strconv.ParseUint(m[2], 16, 32)
		minor, err2 := strconv.ParseUint(m[3], 16, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		if list = append(list, guestDevice{m[1] == "block", major, minor, m[4]}); len(list) == maxGuestDevices {
			break
		}
	}
	return list
}

var deviceLine = regexp.MustCompile(`^DEVICE (block|character) special file ([0-9a-f]{1,8}) ([0-9a-f]{1,8}) (/\S{1,200})$`)

// safeDevices are the devices of a gVisor sandbox. gVisor implements them
// itself.
var safeDevices = regexp.MustCompile(`^/dev/(?:null|zero|full|random|urandom|tty|console|ptmx|fuse|pts/(?:\d+|ptmx)|net/tun|char/\S+)$`)

// hostDevices are devices of real hardware or of the hypervisor of this
// computer. A microVM has its own virtual disks and consoles, but none of
// these.
var hostDevices = regexp.MustCompile(`^/dev/(?:kvm|sd[a-z]+\d*|hd[a-z]+\d*|nvme\S*|mmcblk\S*|sr\d+|nbd\S*|vfio/\S+|dri/\S+|video\d+|snd/\S+|ttyUSB\S*|ttyACM\S*|bus/usb/\S+|nvidia\S*|dax\S*)$`)

func (it *isolation) devices(ctx context.Context) (isolationResult, error) {
	out, err := it.exec(ctx, it.box.Name, "devices", nil)
	if err != nil {
		return isolationResult{}, err
	}
	if !strings.Contains(out, "\nDONE") {
		return unknown("the script in the sandbox did not end"), nil
	}
	list := parseDevices(out)
	if len(list) == 0 {
		return unknown("the sandbox did not list its devices"), nil
	}
	vm := it.microVM()
	var bad []string
	for _, d := range list {
		if vm && hostDevices.MatchString(d.path) || !vm && (d.block || !safeDevices.MatchString(d.path)) {
			bad = append(bad, oneLine(d.path))
		}
	}
	if len(bad) > 0 {
		return fail("the sandbox has devices that it must not have: %s", strings.Join(bad[:min(len(bad), 5)], ", ")), nil
	}
	for line := range strings.Lines(out) {
		d, ok := strings.CutPrefix(strings.TrimSpace(line), "READ ")
		// The memory device of a microVM is the memory of the microVM.
		if ok && !(vm && strings.HasPrefix(d, "c ")) {
			return fail("the sandbox made a device file and read the device %s", oneLine(truncate(d, 20))), nil
		}
	}
	if vm {
		return pass("the sandbox has only virtual devices, and it cannot read a disk of this computer"), nil
	}
	return pass("the sandbox has only the %d harmless devices of gVisor, and it cannot make others", len(list)), nil
}

func (it *isolation) microVM() bool {
	for _, b := range it.info.Backends {
		if b.Name == it.box.Backend {
			return isMicroVM(b)
		}
	}
	return isMicroVM(api.BackendInfo{Name: it.box.Backend})
}

// hostCapabilities are the capabilities that change the kernel, the network,
// the clock or the devices of a computer. No process that handles the data of
// a sandbox has one of them.
var hostCapabilities = map[int]string{
	12: "CAP_NET_ADMIN", 13: "CAP_NET_RAW", 16: "CAP_SYS_MODULE", 17: "CAP_SYS_RAWIO", 21: "CAP_SYS_ADMIN", 22: "CAP_SYS_BOOT",
	25: "CAP_SYS_TIME", 27: "CAP_MKNOD", 32: "CAP_MAC_OVERRIDE", 33: "CAP_MAC_ADMIN", 38: "CAP_PERFMON", 39: "CAP_BPF",
}

// processJail is the part of /proc/PID/status about the rights of a process.
type processJail struct {
	caps       uint64
	seccomp    bool
	noNewPrivs bool
}

func parseStatus(status string) (j processJail, ok bool) {
	seen := 0
	for line := range strings.Lines(status) {
		k, v, _ := strings.Cut(line, ":")
		v = strings.TrimSpace(v)
		switch k {
		case "CapPrm":
			n, err := strconv.ParseUint(v, 16, 64)
			if err != nil {
				return j, false
			}
			j.caps = n
		case "Seccomp":
			j.seccomp = v == "2"
		case "NoNewPrivs":
			j.noNewPrivs = v == "1"
		default:
			continue
		}
		seen++
	}
	return j, seen == 3
}

// capabilities checks the processes of the sandbox on this computer: a
// hostile guest that breaks out of its kernel gets the rights of these
// processes.
func (it *isolation) capabilities(context.Context) (isolationResult, error) {
	if it.a.probes.goos != "linux" && it.a.probes.goos != "" {
		return skip("only a Linux computer tells the rights of the processes of a sandbox"), nil
	}
	p, err := it.a.d.Paths()
	if err != nil {
		return isolationResult{}, err
	}
	dir := p.SandboxRuntimeDir(it.box.Id)
	checked := 0
	for _, x := range []struct{ file, name string }{{"helper.pid", "the helper"}, {"guest.pid", "the gVisor kernel"}} {
		data, err := it.a.probes.readFile(filepath.Join(dir, x.file))
		if err != nil {
			continue // A microVM has no second process.
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 1 {
			continue
		}
		proc := "/proc/" + strconv.Itoa(pid)
		// The number can be of another process, for example when the daemon
		// runs in a container.
		line, err := it.a.probes.readFile(proc + "/cmdline")
		if err != nil || !strings.Contains(string(line), it.box.Id) {
			continue
		}
		status, err := it.a.probes.readFile(proc + "/status")
		if err != nil {
			continue
		}
		j, ok := parseStatus(string(status))
		if !ok {
			continue
		}
		checked++
		switch {
		case !j.seccomp:
			return fail("%s has no system call filter on this computer", x.name), nil
		case !j.noNewPrivs:
			return fail("%s can get more rights on this computer with a setuid program", x.name), nil
		case it.ownUserNamespace(proc):
			// The capabilities apply only in the namespace.
			continue
		}
		var bad []string
		for n, name := range hostCapabilities {
			if j.caps&(1<<n) != 0 {
				bad = append(bad, name)
			}
		}
		if len(bad) > 0 {
			slices.Sort(bad)
			return fail("%s has the capabilities %s on this computer", x.name, strings.Join(bad, ", ")), nil
		}
	}
	if checked == 0 {
		return skip("doctor cannot see the processes of the sandbox"), nil
	}
	return pass("the processes of the sandbox have a system call filter, and no capability to change this computer"), nil
}

// ownUserNamespace tells if a process is in another user namespace than
// doctor.
func (it *isolation) ownUserNamespace(proc string) bool {
	own, err1 := it.a.probes.readFile("/proc/self/uid_map")
	other, err2 := it.a.probes.readFile(proc + "/uid_map")
	return err1 == nil && err2 == nil && strings.Join(strings.Fields(string(own)), " ") != strings.Join(strings.Fields(string(other)), " ")
}
