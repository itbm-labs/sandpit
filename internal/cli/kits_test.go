package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/pkg/api"
)

var updateKitGolden = flag.Bool("update", false, "write the golden help of the kit commands")

// assertClean fails the test when s has a raw character that can change
// what a terminal shows: a control character other than a new line, DEL,
// a C1 control character, a bidi control or a line or paragraph
// separator.
func assertClean(t *testing.T, what, s string) {
	t.Helper()
	for _, r := range s {
		switch {
		case r == '\n':
		case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0,
			r == 0x061c, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069,
			r == 0x2028, r == 0x2029:
			t.Errorf("%s has the raw character %U: %q", what, r, s)
			return
		}
	}
}

// kitHelp returns the help of the kit commands and of recreate: the use
// line, the aliases, the short and long text, the examples and the flags
// of each command. The flags of the root command are not in it.
func kitHelp(t *testing.T) string {
	t.Helper()
	root := NewRootCommand(Deps{})
	var b strings.Builder
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		fmt.Fprintf(&b, "== %s ==\n", c.CommandPath())
		fmt.Fprintf(&b, "Use: %s\n", c.Use)
		if len(c.Aliases) > 0 {
			fmt.Fprintf(&b, "Aliases: %s\n", strings.Join(c.Aliases, ", "))
		}
		fmt.Fprintf(&b, "Short: %s\n", c.Short)
		if c.Long != "" {
			fmt.Fprintf(&b, "\n%s\n", c.Long)
		}
		if c.Example != "" {
			fmt.Fprintf(&b, "\nExamples:\n%s\n", c.Example)
		}
		if f := c.LocalFlags().FlagUsages(); f != "" {
			fmt.Fprintf(&b, "\nFlags:\n%s", f)
		}
		b.WriteString("\n")
		for _, s := range c.Commands() {
			if !s.Hidden && s.Name() != "help" {
				walk(s)
			}
		}
	}
	for _, name := range []string{"kit", "recreate"} {
		c, _, err := root.Find([]string{name})
		if err != nil || c.Name() != name {
			t.Fatalf("no command %s: %v", name, err)
		}
		walk(c)
	}
	return b.String()
}

// TestKitHelpGolden checks the help of the kit commands and of recreate.
// Run go test -run TestKitHelpGolden -update to write the golden file
// again.
func TestKitHelpGolden(t *testing.T) {
	got := kitHelp(t)
	path := filepath.Join("testdata", "kit-help.golden")
	if *updateKitGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run go test -run TestKitHelpGolden -update)", path, err)
	}
	if got != string(want) {
		t.Errorf("the help of the kit commands changed: run go test -run TestKitHelpGolden -update, and check the diff\ngot:\n%s", got)
	}
}

// TestKitFlags checks that run, create and recreate have the kit flags.
func TestKitFlags(t *testing.T) {
	root := NewRootCommand(Deps{})
	names := append([]string{"kit", "reject-capability"}, kitOptionFlags...)
	for _, cmd := range []string{"run", "create", "recreate"} {
		c, _, err := root.Find([]string{cmd})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if c.Flags().Lookup(n) == nil {
				t.Errorf("%s has no --%s", cmd, n)
			}
		}
		if c.GroupID != "life" {
			t.Errorf("%s is in the group %q", cmd, c.GroupID)
		}
	}
	// Each kit option flag only changes a new sandbox.
	for _, n := range append([]string{"reject-capability"}, kitOptionFlags...) {
		if !slices.Contains(specFlags, n) {
			t.Errorf("specFlags has no %s", n)
		}
	}
}

func TestSplitKitArg(t *testing.T) {
	for _, tc := range []struct {
		in            string
		ref           string
		names, values []string
		err           string
	}{
		{in: "acme/kit:1", ref: "acme/kit:1"},
		{in: "acme/kit:1,a=1", ref: "acme/kit:1", names: []string{"a"}, values: []string{"1"}},
		{in: "acme/kit:1,a=1,2,b=x=y", ref: "acme/kit:1", names: []string{"a", "b"}, values: []string{"1,2", "x=y"}},
		{in: "acme/kit:1,a=1,,b=", ref: "acme/kit:1", names: []string{"a", "b"}, values: []string{"1,", ""}},
		{in: "oci-layout:/k:1,token=s3cret", ref: "oci-layout:/k:1", names: []string{"token"}, values: []string{"s3cret"}},
		{in: "https://github.com/acme/kits#ref=v1&path=lint,level=strict", ref: "https://github.com/acme/kits#ref=v1&path=lint", names: []string{"level"}, values: []string{"strict"}},
		{in: "git@github.com:acme/kits.git#path=lint", ref: "git@github.com:acme/kits.git#path=lint"},
		{in: "", err: "the kit reference is missing"},
		{in: " ,a=1", err: "the kit reference is missing"},
		{in: "a=s3cret", err: "the value must start with the kit reference"},
		{in: "acme/kit:1,s3cret", err: "the text after the reference must be NAME=VALUE"},
		{in: "acme/kit:1,", err: "the text after the reference must be NAME=VALUE"},
		{in: "acme/kit:1,=s3cret", err: "argument 1 has no name"},
		{in: "acme/kit:1,a=1,a=s3cret", err: "argument 2 has the name of an argument before it"},
	} {
		ref, names, values, err := splitKitArg(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("splitKitArg(%q) error %v, want %q", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || ref != tc.ref || !slices.Equal(names, tc.names) || !slices.Equal(values, tc.values) {
			t.Errorf("splitKitArg(%q) = %q %q %q %v", tc.in, ref, names, values, err)
		}
	}
	k, err := parseKitArg("acme/kit:1")
	if err != nil || k.Ref != "acme/kit:1" || k.Args != nil {
		t.Errorf("parseKitArg with no arguments = %+v, %v", k, err)
	}
	k, err = parseKitArg("acme/kit:1,a=1,b=2")
	if err != nil || k.Args == nil || len(*k.Args) != 2 || (*k.Args)["a"] != "1" || (*k.Args)["b"] != "2" {
		t.Errorf("parseKitArg = %+v, %v", k, err)
	}
}

// kitArgErrors are the forms of the errors of splitKitArg. None has a
// part of the value.
var kitArgErrors = regexp.MustCompile(`^(the kit reference is missing|the value must start with the kit reference, before the arguments|the text after the reference must be NAME=VALUE|argument [0-9]+ has no name|argument [0-9]+ has the name of an argument before it)$`)

func FuzzParseKitArg(f *testing.F) {
	for _, s := range []string{
		"acme/kit:1", "acme/kit:1,a=1,b=2", "acme/kit:1,a=1,2", "a=1", ",", "acme/kit:1,=x",
		"oci-layout:./k:1,token=s3cret", "acme/kit:1,a=1,a=2", "acme/kit:1,a=1,,b=", "\x00,\xff=\u202e",
		"https://github.com/acme/kits#ref=v1&path=lint,level=strict",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		k, err := parseKitArg(s)
		ref, names, values, serr := splitKitArg(s)
		if (err == nil) != (serr == nil) {
			t.Fatalf("parseKitArg error %v, splitKitArg error %v", err, serr)
		}
		if err != nil {
			if !kitArgErrors.MatchString(err.Error()) {
				t.Fatalf("error %q is not one of the known forms", err)
			}
			return
		}
		if strings.TrimSpace(ref) == "" || strings.Contains(ref, ",") || strings.Contains(ref, "=") && !gitsource.Is(ref) || k.Ref != ref {
			t.Fatalf("ref %q (kit %q)", ref, k.Ref)
		}
		if len(names) != len(values) {
			t.Fatalf("%d names, %d values", len(names), len(values))
		}
		// The parts give s again.
		var b strings.Builder
		b.WriteString(ref)
		seen := map[string]bool{}
		for i, n := range names {
			if n == "" || strings.ContainsAny(n, ",=") || seen[n] {
				t.Fatalf("bad name %q", n)
			}
			seen[n] = true
			b.WriteString("," + n + "=" + values[i])
		}
		if b.String() != s {
			t.Fatalf("parts %q %q %q give %q, not %q", ref, names, values, b.String(), s)
		}
		switch {
		case len(names) == 0 && k.Args != nil:
			t.Fatalf("args %v with no names", *k.Args)
		case len(names) > 0 && (k.Args == nil || len(*k.Args) != len(names)):
			t.Fatalf("args %v for names %q", k.Args, names)
		}
		for i, n := range names {
			if (*k.Args)[n] != values[i] {
				t.Fatalf("arg %s = %q, want %q", n, (*k.Args)[n], values[i])
			}
		}
	})
}

func TestLayoutRef(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	for _, tc := range []struct{ in, want string }{
		{"oci-layout:build/kit:1", "oci-layout:" + filepath.Join(h.wd, "build", "kit") + ":1"},
		{"oci-layout:build/kit", "oci-layout:" + filepath.Join(h.wd, "build", "kit")},
		{"oci-layout:./v1.2/kit", "oci-layout:" + filepath.Join(h.wd, "v1.2", "kit")},
		{"oci-layout:~/kits/a:2", "oci-layout:" + filepath.Join(h.env["HOME"], "kits", "a") + ":2"},
		{"oci-layout:/abs/kit:1", "oci-layout:/abs/kit:1"},
		{"oci-layout:", "oci-layout:"},
		{"acme/kit:1", "acme/kit:1"},
		{"./kit", "./kit"},
	} {
		got, err := a.layoutRef(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("layoutRef(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestSameKits(t *testing.T) {
	sb := &api.Sandbox{Kit: &api.SandboxKitSummary{Refs: []string{"docker.io/acme/kit:1", "docker.io/acme/tools:2"}}}
	for _, tc := range []struct {
		refs []string
		want bool
	}{
		{[]string{"acme/kit:1", "acme/tools:2"}, true},
		{[]string{"docker.io/acme/kit:1", "docker.io/acme/tools:2"}, true},
		{[]string{"acme/tools:2", "acme/kit:1"}, false},
		{[]string{"acme/kit:1"}, false},
		{[]string{"acme/kit:2", "acme/tools:2"}, false},
	} {
		var refs []api.KitRefArgs
		for _, r := range tc.refs {
			refs = append(refs, api.KitRefArgs{Ref: r})
		}
		if got := sameKits(sb, refs); got != tc.want {
			t.Errorf("sameKits(%q) = %v", tc.refs, got)
		}
	}
	if sameKits(&api.Sandbox{}, []api.KitRefArgs{{Ref: "acme/kit:1"}}) {
		t.Error("a sandbox with no kits has the kits")
	}
}

func TestOptionalTypes(t *testing.T) {
	got := optionalTypes([]api.KitCapability{
		{Type: "com.docker.sandbox/volume@1", Name: ptr("cache")},
		{Type: "volume@1", Name: ptr("data")},
		{Type: "volume@1", Name: ptr("cache")},
		{Type: "clipboard@1"},
		{Type: ""},
	})
	want := []optionalType{{typ: "volume@1", text: "volume@1 (cache, data)"}, {typ: "clipboard@1", text: "clipboard@1"}}
	if !slices.Equal(got, want) {
		t.Errorf("optionalTypes = %+v, want %+v", got, want)
	}
}

func TestAcceptTypes(t *testing.T) {
	ins := &api.KitInspection{
		Widenings: []api.KitWidening{
			{Kind: "network.runtime.allow", Type: "com.docker.sandbox/network-policy@2"},
			{Kind: "network.runtime.deny", Type: "network-policy@2"},
		},
		Capabilities: []api.KitCapability{
			{Type: "volume@1"},
			{Type: "clipboard@1", Decision: &api.KitCapabilityDecision{Accepted: false}},
			{Type: "env@1", Decision: &api.KitCapabilityDecision{Accepted: true}},
			{Type: ""},
		},
	}
	if got := acceptTypes(ins); !slices.Equal(got, []string{"network-policy@2", "volume@1", "env@1"}) {
		t.Errorf("acceptTypes = %q", got)
	}
	// The list has at most maxAcceptTypes types.
	ins = &api.KitInspection{}
	for i := range 2 * maxAcceptTypes {
		ins.Capabilities = append(ins.Capabilities, api.KitCapability{Type: fmt.Sprintf("t%d@1", i)})
	}
	if got := acceptTypes(ins); len(got) != maxAcceptTypes {
		t.Errorf("acceptTypes has %d types", len(got))
	}
}

// hostileInspection returns a kit inspection with control and bidi
// characters in the kit text.
func hostileInspection() *api.KitInspection {
	return &api.KitInspection{
		Kits: []api.Kit{{
			Ref: "docker.io/acme/kit:1", Kind: api.KitKindWorkload, DisplayName: ptr("Acme\x1b]0;pwn\a"),
			Version: ptr("1\u202e2"), Digest: "sha256:" + strings.Repeat("ab", 32),
		}},
		Capabilities: []api.KitCapability{
			{Type: "com.docker.sandbox/network-policy@2", Claimed: true, Decision: &api.KitCapabilityDecision{Accepted: true}, Kit: ptr("docker.io/acme/kit:1")},
			{Type: "volume@1", Name: ptr("cache\x1b[2J"), Claimed: true, Optional: ptr(true), Decision: &api.KitCapabilityDecision{Accepted: true}},
			{Type: "clipboard@1", Claimed: true, Optional: ptr(true), Decision: &api.KitCapabilityDecision{Accepted: false, Message: ptr("turned off\u2028by the user")}},
		},
		Surface: map[string]any{
			"network.runtime.allow": []any{"api.example.com", "evil\a.example.net"},
			"privileged":            false,
			"env":                   map[string]any{"A": "b\x1b"},
		},
		Widenings: []api.KitWidening{{
			Kind: "network.runtime.allow", Type: "network-policy@2", Detail: ptr("evil.example.net\nroot"), Warning: ptr("\x1b]52;c;cHdu\a"),
		}},
		Warnings: &[]string{"a warning\u2069"},
	}
}

// checkHostileInspection checks the summary of hostileInspection.
func checkHostileInspection(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{
		`Acme\x1b]0;pwn\a`,
		`1\u202e2`,
		"sha256:abababababab",
		`cache\x1b[2J`,
		`skipped: turned off\u2028by the user`,
		"network-policy@2",
		`network.runtime.allow: api.example.com, evil\a.example.net`,
		`env: {"A":"b\u001b"}`,
		"New permissions (no grant covers them):",
		`New: network.runtime.allow (network-policy@2): evil.example.net\nroot`,
		`Warning: \x1b]52;c;cHdu\a`,
		`Warning: a warning\u2069`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary has no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "privileged") {
		t.Errorf("summary shows an empty entry:\n%s", out)
	}
	assertClean(t, "summary", out)
}

func TestKitPull(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "kit", "pull", "acme/kit:1")
	if got := h.srv.KitPulls(); !slices.Equal(got, []string{"acme/kit:1"}) {
		t.Errorf("pulls %q", got)
	}
	if !strings.HasPrefix(h.out(), "Pulled docker.io/acme/kit:1 (sha256:") || !strings.Contains(h.errs(), "Pulling acme/kit:1...") {
		t.Errorf("pull: %q, %q", h.out(), h.errs())
	}

	// A relative layout path becomes absolute, and keeps its tag.
	h.mustRun(0, "-q", "kit", "pull", "oci-layout:build/kit:2")
	want := "oci-layout:" + filepath.Join(h.wd, "build", "kit") + ":2"
	if got := h.srv.KitPulls(); got[len(got)-1] != want || h.out() != want+"\n" {
		t.Errorf("pull of a layout: %q, %q", got, h.out())
	}

	h.mustRun(0, "--format", "json", "kit", "pull", "acme/kit:1")
	var k api.Kit
	if err := json.Unmarshal(h.stdout.Bytes(), &k); err != nil || k.Ref != "docker.io/acme/kit:1" {
		t.Errorf("json: %v %q", err, h.out())
	}

	// A folder needs a build.
	if code := h.run("kit", "pull", "./kit"); code != exitSandpit || !strings.Contains(h.errs(), "sandpit kit build ./kit") {
		t.Errorf("pull of a folder: exit %d, %q", code, h.errs())
	}
	// A failed pull gives the error of the operation.
	h.srv.SetFailKitPull(&api.Error{Code: "unavailable", Message: "the registry is down"})
	if code := h.run("kit", "pull", "acme/other:1"); code == 0 || !strings.Contains(h.errs(), "the registry is down") {
		t.Errorf("failed pull: exit %d, %q", code, h.errs())
	}
	if code := h.run("kit", "pull"); code != exitSandpit {
		t.Errorf("pull with no reference: exit %d", code)
	}
}

func TestKitLs(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "--format", "json", "kit", "ls")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("empty json list: %q", h.out())
	}
	evil := "Acme\x1b]0;pwn\a\u202eevil\u0085"
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/kit:1", DisplayName: ptr(evil), Version: ptr("1\n2"),
		Capabilities: []string{"volume@1"}, Kind: api.KitKindMixin, SizeBytes: 2048})
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/a:1"})

	h.mustRun(0, "kit", "ls")
	out := h.out()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") || !strings.Contains(lines[0], "CAPABILITIES") ||
		!strings.Contains(lines[1], "docker.io/acme/a:1") || !strings.Contains(lines[2], "docker.io/acme/kit:1") {
		t.Fatalf("table:\n%s", out)
	}
	for _, want := range []string{`Acme\x1b]0;pwn\a\u202eevil\u0085`, `1\n2`, "mixin", "2.0 KiB"} {
		if !strings.Contains(lines[2], want) {
			t.Errorf("row has no %q: %q", want, lines[2])
		}
	}
	assertClean(t, "kit ls", out)

	// The column of the signatures shows only when a signature was checked.
	if strings.Contains(lines[0], "SIGNED") {
		t.Errorf("header %q", lines[0])
	}
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/signed:1", SignedBy: &[]string{"SHA256:abc"}})
	h.mustRun(0, "kit", "ls")
	if out := h.out(); !strings.Contains(out, "SIGNED BY") || !strings.Contains(out, "SHA256:abc") {
		t.Errorf("table:\n%s", out)
	}
	h.mustRun(0, "kit", "rm", "docker.io/acme/signed:1")

	h.mustRun(0, "-q", "kit", "ls")
	if h.out() != "docker.io/acme/a:1\ndocker.io/acme/kit:1\n" {
		t.Errorf("quiet: %q", h.out())
	}

	h.mustRun(0, "--format", "json", "kit", "ls")
	assertClean(t, "kit ls json", h.out())
	var list []api.Kit
	if err := json.Unmarshal(h.stdout.Bytes(), &list); err != nil || len(list) != 2 || str(list[1].DisplayName) != evil {
		t.Errorf("json: %v %+v", err, list)
	}
}

func TestKitRm(t *testing.T) {
	h := newHarness(t)
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/kit:1"})
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/free:1"})
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Kit: &api.SandboxKitSummary{Refs: []string{"docker.io/acme/kit:1"}}})
	if code := h.run("kit", "rm", "acme/kit:1"); code != exitSandpit || !strings.Contains(h.errs(), "in use") || !strings.Contains(h.errs(), "sandpit rm box") {
		t.Errorf("rm of a kit in use: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "kit", "rm", "acme/free:1")
	if h.out() != "acme/free:1\n" || len(h.srv.Kits()) != 1 {
		t.Errorf("rm: %q, %d kits", h.out(), len(h.srv.Kits()))
	}
	if code := h.run("kit", "rm", "acme/none:1"); code != exitSandpit || !strings.Contains(h.errs(), "sandpit kit ls") {
		t.Errorf("rm of an unknown kit: exit %d, %q", code, h.errs())
	}
}

func TestKitInspect(t *testing.T) {
	h := newHarness(t)
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/kit:1", Capabilities: []string{"volume@1", "clipboard@1"}})
	h.mustRun(0, "kit", "inspect", "acme/kit:1,region=eu,tags=a,b", "--reject-capability", "clipboard@1")
	var req api.KitInspectRequest
	h.body("POST", "/v1/kits/inspect", &req)
	if len(req.Kits) != 1 || req.Kits[0].Ref != "acme/kit:1" || req.Kits[0].Args == nil ||
		(*req.Kits[0].Args)["region"] != "eu" || (*req.Kits[0].Args)["tags"] != "a,b" ||
		req.RejectCapabilities == nil || !slices.Equal(*req.RejectCapabilities, []string{"clipboard@1"}) {
		t.Errorf("request %+v", req)
	}
	for _, want := range []string{"Kits:", "Capabilities:", "not supported", "Not supported: volume@1", "New permissions: none."} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("summary has no %q:\n%s", want, h.out())
		}
	}

	h.srv.SetKitInspection(hostileInspection())
	h.mustRun(0, "kit", "inspect", "acme/kit:1")
	checkHostileInspection(t, h.out())

	h.mustRun(0, "--format", "json", "kit", "inspect", "acme/kit:1")
	assertClean(t, "inspect json", h.out())
	var ins api.KitInspection
	if err := json.Unmarshal(h.stdout.Bytes(), &ins); err != nil || len(ins.Widenings) != 1 || str(ins.Kits[0].DisplayName) != "Acme\x1b]0;pwn\a" {
		t.Errorf("json: %v %+v", err, ins)
	}

	h.srv.SetKitInspection(nil)
	if code := h.run("kit", "inspect", "acme/none:1"); code != exitSandpit || !strings.Contains(h.errs(), "sandpit kit pull") {
		t.Errorf("inspect of an unknown kit: exit %d, %q", code, h.errs())
	}
	// An error about a kit value never has the value.
	if code := h.run("kit", "inspect", "acme/kit:1,token=hunter2,=x"); code != exitSandpit ||
		!strings.Contains(h.errs(), "bad kit value 1: argument 2 has no name") || strings.Contains(h.errs(), "hunter2") {
		t.Errorf("bad value: exit %d, %q", code, h.errs())
	}
}

func TestKitSelection(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1,token=s3cret")
	h.mustRun(0, "kit", "selection", "box")
	out := h.out()
	for _, want := range []string{
		"Kits of sandbox box:\n  docker.io/acme/kit:1 (arguments: token)\nPhase: runtime\n",
		"Selected capabilities:\n  none\n",
		"Skipped capabilities:\n  none\n",
		"Permissions:\n  none\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("selection has no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "s3cret") || strings.Contains(out, "redacted") {
		t.Errorf("selection shows an argument value:\n%s", out)
	}
	for _, args := range [][]string{{"kit", "selection", "box", "--json"}, {"--format", "json", "kit", "selection", "box"}} {
		h.mustRun(0, args...)
		var sk api.SandboxKit
		if err := json.Unmarshal(h.stdout.Bytes(), &sk); err != nil || len(sk.Refs) != 1 || sk.Refs[0].Ref != "docker.io/acme/kit:1" {
			t.Errorf("%q: %v %q", args, err, h.out())
		}
		if strings.Contains(h.out(), "s3cret") {
			t.Errorf("%q shows an argument value", args)
		}
	}
	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	if code := h.run("kit", "selection", "plain"); code != exitSandpit || !strings.Contains(h.errs(), "has no kits") {
		t.Errorf("selection of a sandbox with no kits: exit %d, %q", code, h.errs())
	}
}

func TestPrintSandboxKit(t *testing.T) {
	sk := &api.SandboxKit{
		Refs:  []api.KitRefArgs{{Ref: "docker.io/acme/kit:1", Args: &map[string]string{"token": "s3cret", "region": "eu"}}},
		Phase: ptr(api.KitPhase("install")),
		Selection: &api.KitSelection{
			Selected: &[]map[string]any{{
				"kit": "docker.io/acme/kit:1", "path": "/capabilities/0", "name": "net\x1b[2J",
				"members": []any{"capabilities[0]"}, "types": []any{"network-policy@2"},
			}},
			Skipped: &[]map[string]any{{
				"kit": "docker.io/acme/kit:1", "path": "/capabilities/1", "name": "cache",
				"members": []any{"capabilities[1].group.capabilities[0]"}, "rejected": []any{"com.docker.sandbox/volume@1"},
				"decisions": []any{
					map[string]any{"accepted": false, "message": "no handler\u202e"},
					map[string]any{"accepted": true},
				},
			}},
		},
		Surface: &map[string]any{
			"network.runtime.allow": []any{"api.example.com"},
			"privileged":            false,
			"mounts":                map[string]any{},
			"env":                   map[string]any{"A": "b"},
		},
		RetainedVolumes: &[]api.KitRetainedVolume{{Name: "vol-1", Path: "/data\x1b[2J", UsedBytes: ptr(int64(3 << 20))}},
	}
	var b bytes.Buffer
	printSandboxKit(&b, "box\x1b", sk)
	out := b.String()
	for _, want := range []string{
		`Kits of sandbox box\x1b:`,
		"  docker.io/acme/kit:1 (arguments: region, token)\n",
		"Phase: install\n",
		`net\x1b[2J`,
		"network-policy@2",
		// An older daemon sends no types: the paths show.
		"capabilities[1].group.capabilities[0]",
		`turned off: volume@1; no handler\u202e`,
		"  network.runtime.allow: api.example.com\n",
		`  env: {"A":"b"}`,
		"The sandbox got these kept volumes of an earlier sandbox again, with their data:\n" +
			`  Kept volume: /data\x1b[2J (volume vol-1, 3.0 MiB)` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary has no %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"s3cret", "privileged", "mounts", "com.docker.sandbox/"} {
		if strings.Contains(out, bad) {
			t.Errorf("summary has %q:\n%s", bad, out)
		}
	}
	assertClean(t, "summary", out)
}

func TestKitGrants(t *testing.T) {
	h := newHarness(t)
	h.srv.SetKitGrants(api.KitGrant{
		Id: "0123456789ab", Identity: "docker.io/acme/kit@sha256:ab\x1b[31m\u202e",
		Rejected: &[]string{"com.docker.sandbox/volume@1"}, ApprovedAt: time.Now().UTC(), Surface: map[string]any{},
	})
	h.mustRun(0, "kit", "grants")
	out := h.out()
	for _, want := range []string{"ID", "IDENTITY", "TURNED OFF", "APPROVED", "0123456789ab", `docker.io/acme/kit@sha256:ab\x1b[31m\u202e`, "volume@1"} {
		if !strings.Contains(out, want) {
			t.Errorf("grants have no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "com.docker.sandbox/") {
		t.Errorf("grants show the namespace:\n%s", out)
	}
	assertClean(t, "kit grants", out)
	h.mustRun(0, "-q", "kit", "grants")
	if h.out() != "0123456789ab\n" {
		t.Errorf("quiet: %q", h.out())
	}
	h.mustRun(0, "--format", "json", "kit", "grants")
	var list []api.KitGrant
	if err := json.Unmarshal(h.stdout.Bytes(), &list); err != nil || len(list) != 1 {
		t.Errorf("json: %v %q", err, h.out())
	}

	h.mustRun(0, "kit", "revoke", "0123456789ab")
	if h.out() != "0123456789ab\n" || len(h.srv.KitGrants()) != 0 {
		t.Errorf("revoke: %q, %+v", h.out(), h.srv.KitGrants())
	}
	if code := h.run("kit", "revoke", "0123456789ab"); code != exitSandpit || !strings.Contains(h.errs(), "sandpit kit grants") {
		t.Errorf("revoke of an unknown grant: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "--format", "json", "kit", "grants")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("empty json list: %q", h.out())
	}
}

func TestKitGrant(t *testing.T) {
	h := newHarness(t)
	h.srv.SetKitInspection(hostileInspection())
	h.srv.SetKitCapabilities("acme/kit:1", "network-policy@2", "volume@1", "clipboard@1")

	// The kits have new permissions. With no terminal, the grant needs
	// --yes.
	if code := h.run("kit", "grant", "acme/kit:1", "--reject-capability", "clipboard@1"); code != exitSandpit ||
		!strings.Contains(h.errs(), "needs a confirmation") || !strings.Contains(h.errs(), "--yes") {
		t.Errorf("grant with no terminal: exit %d, %q", code, h.errs())
	}
	checkHostileInspection(t, h.out())
	if n := len(h.srv.KitGrantRequests()); n != 0 {
		t.Fatalf("%d grant requests with no confirmation", n)
	}
	h.term.isTerm = true
	if code := h.run("--no-input", "kit", "grant", "acme/kit:1"); code != exitSandpit || !strings.Contains(h.errs(), "needs a confirmation") {
		t.Errorf("grant with --no-input: exit %d, %q", code, h.errs())
	}
	h.stdin = strings.NewReader("n\n")
	if code := h.run("kit", "grant", "acme/kit:1"); code != exitFailed || !strings.Contains(h.errs(), "Store a grant for these permissions? [y/N]") ||
		!strings.Contains(h.errs(), "cancelled") {
		t.Errorf("grant with the answer no: exit %d, %q", code, h.errs())
	}
	if n := len(h.srv.KitGrantRequests()); n != 0 {
		t.Fatalf("%d grant requests with the answer no", n)
	}

	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "kit", "grant", "acme/kit:1", "--reject-capability", "clipboard@1")
	reqs := h.srv.KitGrantRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d grant requests", len(reqs))
	}
	r := reqs[0]
	if len(r.Kits) != 1 || r.Kits[0].Ref != "acme/kit:1" || r.Accept == nil || !slices.Equal(*r.Accept, []string{"network-policy@2", "volume@1"}) ||
		r.RejectCapabilities == nil || !slices.Equal(*r.RejectCapabilities, []string{"clipboard@1"}) {
		t.Errorf("grant request %+v", r)
	}
	g := h.srv.KitGrants()
	if len(g) != 1 || !strings.Contains(h.out(), "Stored grant "+g[0].Id+" for acme/kit@sha256:") {
		t.Errorf("grant: %q, %+v", h.out(), g)
	}

	// With --yes and JSON, the summary goes to stderr and the grant to
	// stdout.
	h.term.isTerm = false
	h.mustRun(0, "--format", "json", "kit", "grant", "acme/kit:1", "--reject-capability", "clipboard@1", "--yes")
	var got api.KitGrant
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil || got.Id != g[0].Id || !strings.Contains(h.errs(), "New permissions") {
		t.Errorf("json: %v %q %q", err, h.out(), h.errs())
	}

	// The daemon stores no grant when the kits need a type that the
	// summary did not show.
	if code := h.run("kit", "grant", "acme/kit:1", "--yes"); code != exitSandpit || !strings.Contains(h.errs(), "not in the accept list: clipboard@1") {
		t.Errorf("grant with a type that is not accepted: exit %d, %q", code, h.errs())
	}

	// The daemon does not support a type of the kits.
	h.srv.SetKitInspection(nil)
	h.srv.AddKit(api.Kit{Ref: "docker.io/acme/raw:1", Capabilities: []string{"volume@1"}})
	n := len(h.srv.KitGrantRequests())
	if code := h.run("kit", "grant", "acme/raw:1", "--yes"); code != exitSandpit || !strings.Contains(h.errs(), "does not support capability types that the kits need: volume@1") {
		t.Errorf("grant of unsupported types: exit %d, %q", code, h.errs())
	}
	if len(h.srv.KitGrantRequests()) != n {
		t.Error("grant request for unsupported types")
	}
}

func TestKitVolumes(t *testing.T) {
	h := newHarness(t)
	v := h.srv.AddVolume(api.Volume{Sandbox: "box", Path: "/data\x1b[2J", SizeBytes: ptr(int64(1 << 20)), UsedBytes: ptr(int64(512)), Owner: ptr("docker.io/acme/kit:1")})
	tmp := h.srv.AddVolume(api.Volume{Sandbox: "other", Path: "/cache", Storage: api.VolumeStorageTmpfs})

	h.mustRun(0, "kit", "volumes", "ls", "--sandbox", "box")
	reqs := h.srv.RequestsTo("GET", "/v1/volumes")
	if q, _ := url.ParseQuery(reqs[len(reqs)-1].Query); q.Get("sandbox") != "box" {
		t.Errorf("query %q", reqs[len(reqs)-1].Query)
	}
	out := h.out()
	for _, want := range []string{"NAME", "SANDBOX", "STORAGE", v.Name, `/data\x1b[2J`, "block", "1.0 MiB", "512 B", "docker.io/acme/kit:1"} {
		if !strings.Contains(out, want) {
			t.Errorf("volumes have no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, tmp.Name) {
		t.Errorf("volumes of another sandbox:\n%s", out)
	}
	assertClean(t, "kit volumes ls", out)

	h.mustRun(0, "-q", "kit", "volumes", "ls")
	if h.out() != v.Name+"\n"+tmp.Name+"\n" {
		t.Errorf("quiet: %q", h.out())
	}
	h.mustRun(0, "--format", "json", "kit", "volumes", "ls", "--name", tmp.Name)
	var list []api.Volume
	if err := json.Unmarshal(h.stdout.Bytes(), &list); err != nil || len(list) != 1 || list[0].Name != tmp.Name {
		t.Errorf("json: %v %q", err, h.out())
	}

	h.mustRun(0, "kit", "volumes", "rm", v.Name, "--sandbox", "box")
	reqs = h.srv.RequestsTo("DELETE", "/v1/volumes/"+v.Name)
	if len(reqs) != 1 || h.out() != v.Name+"\n" || len(h.srv.Volumes()) != 1 {
		t.Errorf("rm: %d requests, %q, %d volumes", len(reqs), h.out(), len(h.srv.Volumes()))
	} else if q, _ := url.ParseQuery(reqs[0].Query); q.Get("sandbox") != "box" {
		t.Errorf("rm query %q", reqs[0].Query)
	}
	if code := h.run("kit", "volumes", "rm", tmp.Name); code != exitSandpit || !strings.Contains(h.errs(), "tmpfs") {
		t.Errorf("rm of a tmpfs volume: exit %d, %q", code, h.errs())
	}
	if code := h.run("kit", "volumes", "rm"); code != exitSandpit {
		t.Errorf("rm with no volume: exit %d", code)
	}
}

func TestKitHostMounts(t *testing.T) {
	h := newHarness(t)
	m := h.srv.AddHostMount(api.HostMount{Identity: "docker.io/acme/kit", Path: "/home/agent/.cache\u202e", SizeBytes: ptr(int64(4096))})
	used := h.srv.AddHostMount(api.HostMount{Identity: "docker.io/acme/other", Path: "/x", InUse: ptr(true)})

	h.mustRun(0, "kit", "host-mounts", "ls", "--ref", "acme/kit:1")
	reqs := h.srv.RequestsTo("GET", "/v1/kits/host-mounts")
	if q, _ := url.ParseQuery(reqs[len(reqs)-1].Query); q.Get("ref") != "acme/kit:1" {
		t.Errorf("query %q", reqs[len(reqs)-1].Query)
	}
	out := h.out()
	for _, want := range []string{"ID", "HOST PATH", m.Id, `/home/agent/.cache\u202e`, "4.0 KiB", m.HostPath} {
		if !strings.Contains(out, want) {
			t.Errorf("folders have no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, used.Id) {
		t.Errorf("folders of another kit:\n%s", out)
	}
	assertClean(t, "kit host-mounts ls", out)

	// A relative layout path becomes absolute.
	h.mustRun(0, "-q", "kit", "host-mounts", "ls", "--ref", "oci-layout:rel/kit:1")
	reqs = h.srv.RequestsTo("GET", "/v1/kits/host-mounts")
	if q, _ := url.ParseQuery(reqs[len(reqs)-1].Query); q.Get("ref") != "oci-layout:"+filepath.Join(h.wd, "rel", "kit")+":1" {
		t.Errorf("query of a layout %q", reqs[len(reqs)-1].Query)
	}

	h.mustRun(0, "kit", "host-mounts", "rm", m.Id)
	if h.out() != m.Id+"\n" || len(h.srv.HostMounts()) != 1 {
		t.Errorf("rm: %q, %+v", h.out(), h.srv.HostMounts())
	}
	if code := h.run("kit", "host-mounts", "rm", used.Id); code != exitSandpit || !strings.Contains(h.errs(), "in use") {
		t.Errorf("rm of a folder in use: exit %d, %q", code, h.errs())
	}
}

func TestCreateKits(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "claude", "--name", "box",
		"--kit", "acme/kit:1,region=eu,tags=a,b", "--kit", "acme/tools:2",
		"--reject-capability", "volume@1",
		"--kit-open-url-budget", "5", "--kit-git-identity-config", "off", "--kit-ssh-known-hosts", "kh",
		"--kit-clipboard-isolated=false", "--kit-skills-host-mode", "readonly")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Kits == nil || len(*req.Kits) != 2 {
		t.Fatalf("kits %+v", req.Kits)
	}
	k := *req.Kits
	if k[0].Ref != "acme/kit:1" || k[0].Args == nil || (*k[0].Args)["region"] != "eu" || (*k[0].Args)["tags"] != "a,b" ||
		k[1].Ref != "acme/tools:2" || k[1].Args != nil {
		t.Errorf("kits %+v", k)
	}
	if req.RejectCapabilities == nil || !slices.Equal(*req.RejectCapabilities, []string{"volume@1"}) || req.Template != nil {
		t.Errorf("reject %v, template %v", req.RejectCapabilities, req.Template)
	}
	o := req.KitOptions
	if o == nil || o.OpenUrlBudget == nil || *o.OpenUrlBudget != 5 || str(o.GitIdentityConfig) != "off" ||
		str(o.SshKnownHosts) != filepath.Join(h.wd, "kh") || o.ClipboardIsolated == nil || *o.ClipboardIsolated ||
		o.SkillsHostMode == nil || *o.SkillsHostMode != api.KitOptionsSkillsHostModeReadonly ||
		o.SshAgentSocket != nil || o.OpenUrlIsolated != nil || o.DockerAuthConfig != nil {
		t.Errorf("kit options %+v", o)
	}
	if !strings.Contains(h.errs(), "Creating sandbox box for the agent claude with 2 kits...") || h.out() != "Sandbox box is ready (running).\n" {
		t.Errorf("create: %q, %q", h.out(), h.errs())
	}
	h.srv.Lock()
	for _, r := range h.srv.Requests {
		if strings.HasPrefix(r.Path, "/v1/templates") {
			t.Errorf("request %s %s for a sandbox with kits", r.Method, r.Path)
		}
	}
	h.srv.Unlock()

	// The template of the agent works with mixin kits.
	h.mustRun(0, "create", "claude", "--name", "box3", "--template", "acme/tpl:1", "--kit", "acme/tools:1")
	req = api.SandboxCreate{}
	h.body("POST", "/v1/sandboxes", &req)
	if req.Template == nil || *req.Template != "acme/tpl:1" || req.Kits == nil {
		t.Errorf("request %+v", req)
	}
	// Inspect and grant send the agent of mixin kits.
	h.run("kit", "inspect", "--agent", "claude", "acme/tools:1")
	var ins api.KitInspectRequest
	h.body("POST", "/v1/kits/inspect", &ins)
	if ins.Agent == nil || *ins.Agent != "claude" {
		t.Errorf("inspect request %+v", ins)
	}

	// With no kit option flag, the request has no kit options.
	h.mustRun(0, "create", "claude", "--name", "box2", "--kit", "acme/kit:1")
	req = api.SandboxCreate{}
	h.body("POST", "/v1/sandboxes", &req)
	if req.KitOptions != nil || req.RejectCapabilities != nil || req.Kits == nil || len(*req.Kits) != 1 {
		t.Errorf("request %+v", req)
	}
	if !strings.Contains(h.errs(), "with 1 kit...") {
		t.Errorf("create: %q", h.errs())
	}
}

func TestCreateKitUsage(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--reject-capability", "volume@1"}, "need --kit"},
		{[]string{"--kit-open-url-budget", "3"}, "need --kit"},
		{[]string{"--kit", "acme/kit:1", "--kit-open-url-budget", "10001"}, "from 0 to 10000"},
		{[]string{"--kit", "acme/kit:1", "--kit-open-url-budget", "-1"}, "from 0 to 10000"},
		{[]string{"--kit", "acme/kit:1", "--kit-skills-host-mode", "rw"}, "unknown --kit-skills-host-mode"},
		{[]string{"--kit", "acme/kit:1", "--kit-docker-auth-config", " "}, "--kit-docker-auth-config needs a host path"},
		{[]string{"--kit", "acme/kit:1,token=hunter2,=x"}, "bad --kit value 1: argument 2 has no name"},
		{[]string{"--kit", "acme/kit:1", "--kit", "token=hunter2"}, "bad --kit value 2: the value must start with the kit reference"},
		{[]string{"--kit", "acme/kit:1,token=hunter2,token=x"}, "argument 2 has the name of an argument before it"},
	} {
		args := append([]string{"create", "claude"}, tc.args...)
		if code := h.run(args...); code != exitSandpit || !strings.Contains(h.errs(), tc.want) || strings.Contains(h.errs(), "hunter2") {
			t.Errorf("%q: exit %d, %q", tc.args, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d create requests", n)
	}
}

func TestRunKits(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")

	// The same kits, in another form, use the sandbox.
	h.mustRun(0, "run", "-d", "--name", "box", "--kit", "docker.io/acme/kit:1")
	if h.out() != "Sandbox box runs in the background. Attach to the agent with: sandpit attach box\n" || strings.Contains(h.errs(), "no effect") {
		t.Errorf("run: %q, %q", h.out(), h.errs())
	}
	// With no AGENT, run uses the sandbox of the folder with these kits.
	h.mustRun(0, "run", "-d", "--kit", "acme/kit:1")
	if h.out() != "Sandbox box runs in the background. Attach to the agent with: sandpit attach box\n" {
		t.Errorf("run with no agent: %q, %q", h.out(), h.errs())
	}
	// New arguments have no effect on a sandbox that exists.
	h.mustRun(0, "run", "-d", "--name", "box", "--kit", "acme/kit:1,region=us")
	if !strings.Contains(h.errs(), "To change its kits, run: sandpit recreate box --kit REF") {
		t.Errorf("run with new arguments: %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d create requests", n)
	}

	if code := h.run("run", "-d", "--name", "box", "--kit", "acme/other:1"); code != exitSandpit ||
		!strings.Contains(h.errs(), "sandbox box exists with other kits") || !strings.Contains(h.errs(), "sandpit recreate box --kit REF") {
		t.Errorf("run with other kits: exit %d, %q", code, h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	if code := h.run("run", "-d", "--name", "plain", "--kit", "acme/kit:1"); code != exitSandpit || !strings.Contains(h.errs(), "sandbox plain exists and has no kits") {
		t.Errorf("run of a sandbox with no kits: exit %d, %q", code, h.errs())
	}
	ws := h.workspace("empty")
	if code := h.run("run", "--kit", "acme/kit:1", ws); code != exitSandpit || !strings.Contains(h.errs(), "sandpit run shell --kit REF") {
		t.Errorf("run with no sandbox: exit %d, %q", code, h.errs())
	}
}

// setKitApprovals sets the approvals of the fake, and makes the operations
// take a few polls, so that waitKitOp sees the approvals.
func setKitApprovals(h *harness, aps ...api.Approval) {
	h.srv.Lock()
	h.srv.OpPolls = 3
	h.srv.Approvals = aps
	h.srv.Unlock()
}

func TestCreateKitApproval(t *testing.T) {
	h := newHarness(t)
	evil := kitApproval("ap-kit")
	evil.Kit.DisplayName = ptr("Acme\x1b]0;pwn\a")
	evil.Kit.Widenings[0].Detail = ptr("evil.example.net\u202eten")
	evil.Kit.RetainedVolumes = &[]api.KitRetainedVolume{{Name: "vol-1", Path: "/data\u202e", UsedBytes: ptr(int64(5))}}
	other := kitApproval("ap-other")
	other.Sandbox = "other"
	setKitApprovals(h, other, evil)
	h.term.isTerm = true
	h.stdin = strings.NewReader("a\ny\n")
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")

	h.srv.Lock()
	ans, ok := h.srv.Answers["ap-kit"]
	_, otherAnswered := h.srv.Answers["ap-other"]
	h.srv.Unlock()
	if !ok || ans.Decision != api.ApprovalAnswerDecisionAllow || ans.Scope == nil || *ans.Scope != api.ApprovalAnswerScopeAlways || ans.Reject != nil {
		t.Errorf("answer %+v", ans)
	}
	if otherAnswered {
		t.Error("the approval of another sandbox has an answer")
	}
	errs := h.errs()
	for _, want := range []string{
		"The kits of sandbox box ask for new permissions.\n",
		`Kits: Acme\x1b]0;pwn\a`,
		"Reference: docker.io/acme/kit:1\n",
		`New: network.runtime.allow (network-policy@2): evil.example.net\u202eten`,
		"Warning: privileged gives the sandbox root",
		"Optional: volume@1 (Cache)\n",
		`Kept volume: /data\u202e (volume vol-1, 5 B)`,
		"Allow the new permissions? y: yes, this time; a: always, and store a grant; N: no [y/a/N] ",
		"Turn on the optional capability volume@1 (Cache)? [y/N] ",
		"Allowed the new permissions of the kits, and stored a grant.",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr has no %q:\n%s", want, errs)
		}
	}
	assertClean(t, "stderr", errs)
	if g := h.srv.KitGrants(); len(g) != 1 || g[0].Rejected != nil {
		t.Errorf("grants %+v", g)
	}

	// Yes for this time. The optional capability is off by default.
	h = newHarness(t)
	setKitApprovals(h, kitApproval("ap-kit"))
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n\n")
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")
	h.srv.Lock()
	ans = h.srv.Answers["ap-kit"]
	h.srv.Unlock()
	if ans.Decision != api.ApprovalAnswerDecisionAllow || ans.Scope == nil || *ans.Scope != api.ApprovalAnswerScopeOnce ||
		ans.Reject == nil || !slices.Equal(*ans.Reject, []string{"volume@1"}) {
		t.Errorf("answer %+v", ans)
	}
	if !strings.Contains(h.errs(), "Allowed the new permissions of the kits for this time.") || len(h.srv.KitGrants()) != 0 {
		t.Errorf("stderr %q, grants %+v", h.errs(), h.srv.KitGrants())
	}

	// No is the default.
	h = newHarness(t)
	setKitApprovals(h, kitApproval("ap-kit"))
	h.term.isTerm = true
	h.stdin = strings.NewReader("\n")
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")
	h.srv.Lock()
	ans = h.srv.Answers["ap-kit"]
	h.srv.Unlock()
	if ans.Decision != api.ApprovalAnswerDecisionDeny || ans.Scope == nil || *ans.Scope != api.ApprovalAnswerScopeOnce || ans.Reject != nil {
		t.Errorf("answer %+v", ans)
	}
	if !strings.Contains(h.errs(), "Denied the new permissions of the kits.") || strings.Contains(h.errs(), "optional capability") {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestCreateKitApprovalNoInput(t *testing.T) {
	h := newHarness(t)
	setKitApprovals(h, kitApproval("ap-kit"))
	h.term.isTerm = true
	h.mustRun(0, "--no-input", "create", "claude", "--name", "box", "--kit", "acme/kit:1")
	h.srv.Lock()
	ans, ok := h.srv.Answers["ap-kit"]
	h.srv.Unlock()
	if !ok || ans.Decision != api.ApprovalAnswerDecisionDeny || ans.Scope == nil || *ans.Scope != api.ApprovalAnswerScopeOnce {
		t.Errorf("answer %+v", ans)
	}
	if !strings.Contains(h.errs(), "--no-input is set. Sandpit denies the approval ap-kit.") || strings.Contains(h.errs(), "[y/a/N]") {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestCreateKitApprovalNoName checks a create with no --name: the command
// finds the name of the new sandbox from the target of the operation, and
// answers only the approval of that sandbox.
func TestCreateKitApprovalNoName(t *testing.T) {
	h := newHarness(t)
	mine := kitApproval("ap-mine")
	mine.Sandbox = "claude-" + filepath.Base(h.wd)
	other := kitApproval("ap-other")
	other.Sandbox = "other"
	setKitApprovals(h, other, mine)
	h.mustRun(0, "--no-input", "create", "claude", "--kit", "acme/kit:1")
	h.srv.Lock()
	ans, ok := h.srv.Answers["ap-mine"]
	_, otherAnswered := h.srv.Answers["ap-other"]
	h.srv.Unlock()
	if !ok || ans.Decision != api.ApprovalAnswerDecisionDeny {
		t.Errorf("answer %+v, %v", ans, ok)
	}
	if otherAnswered {
		t.Error("the approval of another sandbox has an answer")
	}
	if !strings.Contains(h.errs(), "Sandpit denies the approval ap-mine.") || strings.Contains(h.errs(), "ap-other") {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestCreateKitApprovalNoTerminal(t *testing.T) {
	h := newHarness(t)
	setKitApprovals(h, kitApproval("ap-kit"))
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")
	h.srv.Lock()
	_, answered := h.srv.Answers["ap-kit"]
	left := len(h.srv.Approvals)
	h.srv.Unlock()
	if answered || left != 1 {
		t.Errorf("answered %v, %d approvals left", answered, left)
	}
	errs := h.errs()
	if !strings.Contains(errs, "Show them with: sandpit approvals") || !strings.Contains(errs, "sandpit approve ap-kit, or: sandpit deny ap-kit") {
		t.Errorf("stderr %q", errs)
	}
	// The hint shows one time.
	if n := strings.Count(errs, "Show them with"); n != 1 {
		t.Errorf("the hint shows %d times:\n%s", n, errs)
	}
}

func TestRecreate(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")
	const path = "/v1/sandboxes/box/recreate"

	h.mustRun(0, "recreate", "box")
	reqs := h.srv.RequestsTo("POST", path)
	if len(reqs) != 1 || strings.TrimSpace(string(reqs[0].Body)) != "{}" {
		t.Fatalf("requests %d, body %q", len(reqs), reqs[0].Body)
	}
	if h.out() != "Sandbox box is made again (running).\n" || !strings.Contains(h.errs(), "Making sandbox box again...") {
		t.Errorf("recreate: %q, %q", h.out(), h.errs())
	}

	// New kits, and all the optional types on again.
	h.mustRun(0, "recreate", "box", "--kit", "acme/kit:2,region=us", "--reject-capability", "")
	reqs = h.srv.RequestsTo("POST", path)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, &raw); err != nil || string(raw["reject_capabilities"]) != "[]" || raw["kit_options"] != nil {
		t.Errorf("body %s", reqs[len(reqs)-1].Body)
	}
	var req api.SandboxRecreate
	h.body("POST", path, &req)
	if req.Kits == nil || len(*req.Kits) != 1 || (*req.Kits)[0].Ref != "acme/kit:2" || (*(*req.Kits)[0].Args)["region"] != "us" {
		t.Errorf("kits %+v", req.Kits)
	}
	h.mustRun(0, "inspect", "box")
	if !strings.Contains(h.out(), "docker.io/acme/kit:2") {
		t.Errorf("inspect after the recreate:\n%s", h.out())
	}

	// Other types turned off and new kit options keep the kits.
	h.mustRun(0, "recreate", "box", "--reject-capability", "volume@1", "--kit-clipboard-isolated=false", "--kit-ssh-agent-socket", "agent.sock")
	req = api.SandboxRecreate{}
	h.body("POST", path, &req)
	if req.Kits != nil || req.RejectCapabilities == nil || !slices.Equal(*req.RejectCapabilities, []string{"volume@1"}) ||
		req.KitOptions == nil || req.KitOptions.ClipboardIsolated == nil || *req.KitOptions.ClipboardIsolated ||
		str(req.KitOptions.SshAgentSocket) != filepath.Join(h.wd, "agent.sock") {
		t.Errorf("request %+v", req)
	}
	if h.out() != "Sandbox box is made again (running).\n" {
		t.Errorf("recreate: %q", h.out())
	}

	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	if code := h.run("recreate", "plain"); code != exitSandpit || !strings.Contains(h.errs(), "has no kits") {
		t.Errorf("recreate of a sandbox with no kits: exit %d, %q", code, h.errs())
	}
	if code := h.run("recreate", "nobox"); code != exitSandpit || !strings.Contains(h.errs(), "nobox") {
		t.Errorf("recreate of an unknown sandbox: exit %d, %q", code, h.errs())
	}
	n := len(h.srv.RequestsTo("POST", path))
	for _, args := range [][]string{
		{"recreate"},
		{"recreate", "box", "--kit", ",token=hunter2"},
		{"recreate", "box", "--kit-open-url-budget", "20000"},
	} {
		if code := h.run(args...); code != exitSandpit || strings.Contains(h.errs(), "hunter2") {
			t.Errorf("%q: exit %d, %q", args, code, h.errs())
		}
	}
	if len(h.srv.RequestsTo("POST", path)) != n {
		t.Error("a recreate request for a bad command")
	}
}

func TestInspectSandboxKits(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Kit: &api.SandboxKitSummary{
		Refs:  []string{"docker.io/acme/kit:1", "docker.io/acme/x\x1b[31m:1"},
		Phase: ptr(api.KitPhase("install\u202e")),
	}})
	h.mustRun(0, "inspect", "box")
	out := h.out()
	for _, want := range []string{"Kits:", `docker.io/acme/kit:1, docker.io/acme/x\x1b[31m:1`, "Kit phase:", `install\u202e`} {
		if !strings.Contains(out, want) {
			t.Errorf("inspect has no %q:\n%s", want, out)
		}
	}
	assertClean(t, "inspect", out)
	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude"})
	h.mustRun(0, "inspect", "plain")
	if strings.Contains(h.out(), "Kits:") {
		t.Errorf("inspect of a sandbox with no kits:\n%s", h.out())
	}
}
