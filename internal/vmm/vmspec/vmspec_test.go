package vmspec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/hosttest"
)

func sample() *VM {
	return &VM{
		CPUs:      2,
		MemoryMiB: 2048,
		BootDir:   hosttest.Path("/data/sandboxes/0123456789ab/guest-files"),
		InitPath:  hosttest.Path("/usr/lib/sandpit/sandpit-init"),
		Disks: []Disk{
			{ID: "sandpit-base", Path: hosttest.Path("/data/templates/disks/abc.ext4"), ReadOnly: true},
			{ID: "sandpit-rw", Path: hosttest.Path("/data/sandboxes/0123456789ab/disk.img")},
		},
		Shares: []Share{
			{Tag: "m0", Path: hosttest.Path("/home/me/app")},
			{Tag: "m1", Path: hosttest.Path("/home/me/ref"), ReadOnly: true},
		},
		Agent:     Agent{Port: 1024, Socket: hosttest.Path("/run/user/1000/sandpit/sb/0123456789ab/agent.sock")},
		Net:       &Net{FD: 3, MAC: "5a:94:ef:e4:0c:de"},
		Console:   Console{FD: 4, Log: hosttest.Path("/run/user/1000/sandpit/sb/0123456789ab/vmm.log")},
		Libkrun:   hosttest.Path("/usr/lib/sandpit/libkrun.so.1"),
		Libkrunfw: hosttest.Path("/usr/lib/sandpit/libkrunfw.so.5"),
	}
}

func TestValidateSample(t *testing.T) {
	if err := sample().Validate(); err != nil {
		t.Fatal(err)
	}
	// The builder VM: no network card, no shares, no console.
	b := sample()
	b.Net, b.Shares, b.Console = nil, nil, Console{}
	b.Disks = b.Disks[1:]
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	// A network socket by path.
	p := sample()
	p.Net = &Net{Path: hosttest.Path("/run/net.sock"), MAC: "02:00:00:00:00:02"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	// A stream network card (OpenVMM): no descriptor and no path.
	s := sample()
	s.Net = &Net{Stream: true, MAC: "5a:94:ef:e4:0c:de"}
	s.Libkrun, s.Libkrunfw, s.Kernel = "", "", hosttest.Path("/lib/sandpit/guest/vmlinux")
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateErrors(t *testing.T) {
	long := hosttest.Path("/") + strings.Repeat("a", MaxPath)
	sock := hosttest.Path("/") + strings.Repeat("s", MaxSocketPath)
	tests := []struct {
		name string
		edit func(*VM)
		want string
	}{
		{"no CPUs", func(v *VM) { v.CPUs = 0 }, "CPUs"},
		{"too many CPUs", func(v *VM) { v.CPUs = MaxCPUs + 1 }, "CPUs"},
		{"little memory", func(v *VM) { v.MemoryMiB = MinMemoryMiB - 1 }, "memory"},
		{"much memory", func(v *VM) { v.MemoryMiB = MaxMemoryMiB + 1 }, "memory"},
		{"no boot folder", func(v *VM) { v.BootDir = "" }, "boot_dir is empty"},
		{"relative boot folder", func(v *VM) { v.BootDir = "guest-files" }, "absolute clean"},
		{"unclean boot folder", func(v *VM) { v.BootDir = hosttest.Path("/data/../etc") }, "absolute clean"},
		{"zero byte", func(v *VM) { v.InitPath = hosttest.Path("/usr/lib/sandpit/x\x00y") }, "zero byte"},
		// JSON would change these bytes to U+FFFD, and libkrun refuses them.
		{"share not UTF-8", func(v *VM) { v.Shares[0].Path = hosttest.Path("/home/me/caf\xe9") }, "UTF-8"},
		{"socket not UTF-8", func(v *VM) { v.Agent.Socket = hosttest.Path("/run/\xff.sock") }, "UTF-8"},
		{"long path", func(v *VM) { v.Libkrun = long }, "bytes"},
		{"relative libkrun", func(v *VM) { v.Libkrun = "libkrun.so.1" }, "libkrun"},
		{"relative libkrunfw", func(v *VM) { v.Libkrunfw = "./libkrunfw.so.5" }, "libkrunfw"},
		{"relative kernel", func(v *VM) { v.Kernel = "Image" }, "kernel"},
		{"many disks", func(v *VM) {
			for i := range MaxDisks {
				v.Disks = append(v.Disks, Disk{ID: fmt.Sprintf("d%d", i), Path: fmt.Sprintf("/d/%d", i)})
			}
		}, "disks"},
		{"empty disk ID", func(v *VM) { v.Disks[0].ID = "" }, "bad ID"},
		{"long disk ID", func(v *VM) { v.Disks[0].ID = strings.Repeat("a", MaxDiskIDLen+1) }, "bad ID"},
		{"upper-case disk ID", func(v *VM) { v.Disks[0].ID = "Base" }, "bad ID"},
		{"disk ID with a space", func(v *VM) { v.Disks[0].ID = "a b" }, "bad ID"},
		{"same disk ID", func(v *VM) { v.Disks[1].ID = v.Disks[0].ID }, "two times"},
		{"same image", func(v *VM) { v.Disks[1].Path = v.Disks[0].Path }, "two times"},
		{"relative image", func(v *VM) { v.Disks[0].Path = "disk.img" }, "absolute"},
		{"many shares", func(v *VM) {
			for i := range MaxShares {
				v.Shares = append(v.Shares, Share{Tag: fmt.Sprintf("x%d", i), Path: hosttest.Path("/x")})
			}
		}, "shares"},
		{"empty tag", func(v *VM) { v.Shares[0].Tag = "" }, "bad tag"},
		{"long tag", func(v *VM) { v.Shares[0].Tag = strings.Repeat("t", MaxTagLen+1) }, "bad tag"},
		{"root tag", func(v *VM) { v.Shares[0].Tag = "/dev/root" }, "bad tag"},
		{"same tag", func(v *VM) { v.Shares[1].Tag = v.Shares[0].Tag }, "two times"},
		{"relative share", func(v *VM) { v.Shares[0].Path = "app" }, "absolute"},
		{"no agent port", func(v *VM) { v.Agent.Port = 0 }, "vsock port"},
		{"any agent port", func(v *VM) { v.Agent.Port = 1<<32 - 1 }, "vsock port"},
		{"no agent socket", func(v *VM) { v.Agent.Socket = "" }, "agent.socket is empty"},
		{"long agent socket", func(v *VM) { v.Agent.Socket = sock }, "too long"},
		{"net with fd and path", func(v *VM) { v.Net.Path = hosttest.Path("/run/net.sock") }, "not both"},
		{"net with nothing", func(v *VM) { v.Net.FD = 0 }, "give fd or path"},
		{"net on stderr", func(v *VM) { v.Net.FD = 2 }, "file descriptor"},
		{"net and console on one fd", func(v *VM) { v.Console.FD = v.Net.FD }, "same descriptor"},
		{"net with a big fd", func(v *VM) { v.Net.FD = 1 << 40 }, "file descriptor"},
		{"net with a long path", func(v *VM) { v.Net.FD, v.Net.Path = 0, sock }, "too long"},
		{"stream net with fd", func(v *VM) { v.Net.Stream = true }, "no fd and no path"},
		{"stream net with path", func(v *VM) { v.Net.FD, v.Net.Path, v.Net.Stream = 0, hosttest.Path("/run/net.sock"), true }, "no fd and no path"},
		{"stream net with no MAC", func(v *VM) { v.Net.FD, v.Net.Stream, v.Net.MAC = 0, true, "" }, "bad MAC"},
		{"stream net with gateway MAC", func(v *VM) { v.Net.FD, v.Net.Stream, v.Net.MAC = 0, true, netconf.GatewayMAC }, "gateway"},
		{"no MAC", func(v *VM) { v.Net.MAC = "" }, "bad MAC"},
		{"upper-case MAC", func(v *VM) { v.Net.MAC = "5A:94:EF:E4:0C:DE" }, "bad MAC"},
		{"long MAC", func(v *VM) { v.Net.MAC = "00:00:00:00:fe:80:00:00:00:00:00:00:02:00:5e:10:00:00:00:01" }, "bad MAC"},
		{"multicast MAC", func(v *VM) { v.Net.MAC = "01:00:5e:00:00:01" }, "multicast"},
		{"zero MAC", func(v *VM) { v.Net.MAC = "00:00:00:00:00:00" }, "zero"},
		{"gateway MAC", func(v *VM) { v.Net.MAC = netconf.GatewayMAC }, "gateway"},
		{"console on stdout", func(v *VM) { v.Console.FD = 1 }, "file descriptor"},
		{"negative console", func(v *VM) { v.Console.FD = -1 }, "file descriptor"},
		{"relative console log", func(v *VM) { v.Console.Log = "vmm.log" }, "console.log"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := sample()
			tt.edit(v)
			err := v.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() = %v, want an error with %q", err, tt.want)
			}
			if _, err := v.Marshal(); err == nil {
				t.Fatal("Marshal accepted a bad description")
			}
		})
	}
}

func TestParseRoundTrip(t *testing.T) {
	v := sample()
	data, err := v.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, v) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, v)
	}
	if hw := got.Net.HardwareAddr(); hw.String() != v.Net.MAC {
		t.Errorf("HardwareAddr() = %v", hw)
	}
	// The JSON names are part of the contract with the helper.
	for _, name := range []string{
		`"cpus"`, `"memory_mib"`, `"boot_dir"`, `"init_path"`, `"disks"`, `"read_only"`,
		`"shares"`, `"tag"`, `"agent"`, `"port"`, `"socket"`, `"net"`, `"fd"`, `"mac"`,
		`"console"`, `"log"`, `"libkrun"`, `"libkrunfw"`,
	} {
		if !bytes.Contains(data, []byte(name)) {
			t.Errorf("the JSON text has no %s:\n%s", name, data)
		}
	}
	// A stream network card keeps its flag, and a card of another kind has
	// no "stream" name.
	if bytes.Contains(data, []byte(`"stream"`)) {
		t.Errorf("the JSON text has \"stream\":\n%s", data)
	}
	st := sample()
	st.Net = &Net{Stream: true, MAC: "5a:94:ef:e4:0c:de"}
	data, err = st.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Parse(data); err != nil || !reflect.DeepEqual(got, st) || !bytes.Contains(data, []byte(`"stream": true`)) {
		t.Errorf("stream round trip: %+v %v\n%s", got, err, data)
	}
	// Empty optional parts are left out.
	min := sample()
	min.Net, min.Console, min.Shares, min.Disks = nil, Console{}, nil, nil
	data, err = min.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`"net"`, `"console"`, `"shares"`, `"disks"`, `"kernel"`} {
		if bytes.Contains(data, []byte(name)) {
			t.Errorf("the JSON text has %s:\n%s", name, data)
		}
	}
}

func TestParseErrors(t *testing.T) {
	good, err := json.Marshal(sample())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", nil, "read the VM description"},
		{"not JSON", []byte("cpus: 2"), "read the VM description"},
		{"unknown field", []byte(strings.Replace(string(good), `"cpus"`, `"tsi":true,"cpus"`, 1)), "unknown field"},
		{"trailing data", append(append([]byte(nil), good...), []byte(" {}")...), "data after"},
		{"wrong type", []byte(`{"cpus":"two"}`), "read the VM description"},
		{"invalid", []byte(`{"cpus":0}`), "CPUs"},
		{"too big", bytes.Repeat([]byte(" "), MaxDescriptionBytes+1), "limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.data)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Parse() = %v, want an error with %q", err, tt.want)
			}
		})
	}
	// White space after the object is not data.
	if _, err := Parse(append(append([]byte(nil), good...), " \n\t"...)); err != nil {
		t.Fatal(err)
	}
}

// FuzzParse checks that Parse never panics, and that each description that
// it accepts is valid and survives a round trip.
func FuzzParse(f *testing.F) {
	good, err := json.Marshal(sample())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add([]byte(`{"cpus":1,"memory_mib":64,"boot_dir":"/b","agent":{"port":1024,"socket":"/a"}}`))
	f.Add([]byte(`{"cpus":1,"memory_mib":64,"boot_dir":"/b","agent":{"port":1,"socket":"/a"},"net":{"path":"/n","mac":"02:00:00:00:00:01"}}`))
	f.Add([]byte(`{"disks":[{"id":"a","path":"/x"},{"id":"a","path":"/y"}]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		vm, err := Parse(data)
		if err != nil {
			return
		}
		if err := vm.Validate(); err != nil {
			t.Fatalf("Parse accepted an invalid description: %v", err)
		}
		out, err := vm.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		again, err := Parse(out)
		if err != nil {
			t.Fatalf("Parse(Marshal()) = %v", err)
		}
		if !reflect.DeepEqual(vm, again) {
			t.Fatalf("round trip:\n got %+v\nwant %+v", again, vm)
		}
	})
}
