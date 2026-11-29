package helperproc

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

// procArgs returns a kern.procargs2 value.
func procArgs(argc uint32, path string, args ...string) []byte {
	b := binary.LittleEndian.AppendUint32(nil, argc)
	b = append(b, path...)
	b = append(b, 0, 0, 0)
	for _, a := range args {
		b = append(b, a...)
		b = append(b, 0)
	}
	return append(b, "HOME=/Users/a\x00"...)
}

func TestParseProcArgs(t *testing.T) {
	args, err := parseProcArgs(procArgs(4, "/usr/lib/sandpit/sandpit-vmm", "sandpit-vmm", "vz", "--config", "/r/vmm.json"))
	if err != nil || !slices.Equal(args, []string{"sandpit-vmm", "vz", "--config", "/r/vmm.json"}) {
		t.Fatalf("args %q %v", args, err)
	}
	if !matchHelperArgs(args, "vz", "/r/vmm.json") || matchHelperArgs(args, "krun", "/r/vmm.json") || matchHelperArgs(args, "vz", "/r/other.json") {
		t.Error("matchHelperArgs")
	}
	// The environment follows the arguments; a smaller count reads less.
	args, err = parseProcArgs(procArgs(2, "/bin/x", "x", "vz", "--config", "c"))
	if err != nil || !slices.Equal(args, []string{"x", "vz"}) || matchHelperArgs(args, "vz", "c") {
		t.Errorf("two arguments %q %v", args, err)
	}
	for _, bad := range [][]byte{
		nil,
		{1, 0, 0},
		procArgs(0, "/bin/x"),
		procArgs(maxProcArgs+1, "/bin/x", "x"),
		binary.LittleEndian.AppendUint32(nil, 1),
		append(binary.LittleEndian.AppendUint32(nil, 1), "/bin/x"...),
		append(binary.LittleEndian.AppendUint32(nil, 2), "/bin/x\x00x\x00y"...),
	} {
		if args, err := parseProcArgs(bad); err == nil {
			t.Errorf("parseProcArgs(%q) = %q, no error", bad, args)
		}
	}
}

func FuzzParseProcArgs(f *testing.F) {
	f.Add(procArgs(4, "/usr/lib/sandpit/sandpit-vmm", "sandpit-vmm", "vz", "--config", "/r/vmm.json"))
	f.Add(procArgs(1, "", ""))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		args, err := parseProcArgs(data)
		if err != nil {
			return
		}
		if len(args) == 0 || len(args) > maxProcArgs {
			t.Fatalf("%d arguments", len(args))
		}
		n := 0
		for _, a := range args {
			if strings.IndexByte(a, 0) >= 0 {
				t.Fatalf("argument %q has a zero byte", a)
			}
			n += len(a) + 1
		}
		if n > len(data) {
			t.Fatalf("%d bytes of arguments from %d bytes", n, len(data))
		}
	})
}
