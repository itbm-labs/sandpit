package sandbox

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestRunLimited(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name    string
		limited []string
		applied *bool
		want    []string
	}{
		{"unknown keeps", []string{"docker", "resource-limits"}, nil, []string{"docker", "resource-limits"}},
		{"not applied adds", []string{"docker"}, &no, []string{"docker", "resource-limits"}},
		{"not applied once", []string{"resource-limits"}, &no, []string{"resource-limits"}},
		{"applied removes", []string{"resource-limits", "docker"}, &yes, []string{"docker"}},
		{"applied, nothing left", []string{"resource-limits"}, &yes, nil},
	}
	for _, tt := range tests {
		in := slices.Clone(tt.limited)
		got := runLimited(in, backend.Status{State: backend.StateRunning, LimitsApplied: tt.applied})
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: runLimited(%v) = %v, want %v", tt.name, tt.limited, got, tt.want)
		}
		if !slices.Equal(in, tt.limited) {
			t.Errorf("%s: runLimited changed its input to %v", tt.name, in)
		}
	}
}

func TestGuestLimited(t *testing.T) {
	const dn = guestproto.LimitedDockerNetwork
	tests := []struct {
		name           string
		limited, guest []string
		want           []string
	}{
		{"adds", []string{"docker"}, []string{dn}, []string{"docker", dn}},
		{"once", []string{"docker", dn}, []string{dn, dn}, []string{"docker", dn}},
		{"removes", []string{dn, "docker", "resource-limits"}, nil, []string{"docker", "resource-limits"}},
		{"nothing left", []string{dn}, []string{}, nil},
		{"empty", nil, nil, nil},
		// The guest cannot add a name that the daemon does not know, or
		// remove a feature of another source.
		{"unknown names", []string{"docker"}, []string{"resource-limits", "evil\x1b[2J", "", dn + " "}, []string{"docker"}},
	}
	for _, tt := range tests {
		in := slices.Clone(tt.limited)
		got := guestLimited(in, tt.guest)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: guestLimited(%q, %q) = %q, want %q", tt.name, tt.limited, tt.guest, got, tt.want)
		}
		if !slices.Equal(in, tt.limited) {
			t.Errorf("%s: guestLimited changed its input to %q", tt.name, in)
		}
	}
}

// FuzzGuestLimited checks that a guest answer adds only known names, each
// one once, and never changes a feature of another source.
func FuzzGuestLimited(f *testing.F) {
	f.Add("docker,resource-limits", "docker-network")
	f.Add("docker-network", "")
	f.Add("", "docker-network,docker-network,x\x00y")
	f.Fuzz(func(t *testing.T, limited, guest string) {
		var l, g []string
		if limited != "" {
			l = strings.Split(limited, ",")
		}
		if guest != "" {
			g = strings.Split(guest, ",")
		}
		got := guestLimited(l, g)
		if got != nil && len(got) == 0 {
			t.Fatal("an empty result is not nil")
		}
		for _, name := range got {
			if !slices.Contains(l, name) && !slices.Contains(guestLimitedNames, name) {
				t.Fatalf("guestLimited(%q, %q) has the new name %q", l, g, name)
			}
		}
		for _, name := range guestLimitedNames {
			want := 0
			if slices.Contains(g, name) {
				want = 1
			}
			if n := countOf(got, name); n != want {
				t.Fatalf("guestLimited(%q, %q) has %s %d times, want %d", l, g, name, n, want)
			}
		}
		for _, name := range l {
			if !slices.Contains(guestLimitedNames, name) && countOf(got, name) != countOf(l, name) {
				t.Fatalf("guestLimited(%q, %q) = %q changed the feature %q of another source", l, g, got, name)
			}
		}
		if again := guestLimited(got, g); !slices.Equal(again, got) {
			t.Fatalf("guestLimited is not stable: %q, then %q", got, again)
		}
	})
}

// countOf returns the number of times that s is in list.
func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

// A start reads the limited features of the guest agent, and the answer of
// the start has them. A reconnect reads them again, and a later start
// replaces them.
func TestStartReadsGuestLimited(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell"})
	g := te.drv.guest(sb.ID)
	setLimited := func(l ...string) {
		g.mu.Lock()
		g.limited = l
		g.mu.Unlock()
	}
	setLimited(guestproto.LimitedDockerNetwork, "made-up\x1b[31m")
	o := te.mustOp(te.m.Start(bg, sb.Name))
	want := []string{"docker", guestproto.LimitedDockerNetwork}
	if o.Sandbox == nil || !slices.Equal(o.Sandbox.Limited, want) {
		t.Fatalf("the start answer has the limited features %+v, want %q", o.Sandbox, want)
	}
	if got := te.get(sb.Name); !slices.Equal(got.Limited, want) {
		t.Fatalf("limited %q, want %q", got.Limited, want)
	}

	// A daemon restart connects to the running sandbox and reads them
	// again.
	setLimited()
	te.reopen()
	eventually(t, "the limited features after a reconnect", func() bool {
		return slices.Equal(te.get(sb.Name).Limited, []string{"docker"})
	})

	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	setLimited(guestproto.LimitedDockerNetwork)
	te.mustOp(te.m.Start(bg, sb.Name))
	if got := te.get(sb.Name); !slices.Equal(got.Limited, want) {
		t.Fatalf("limited after a second start: %q, want %q", got.Limited, want)
	}
	// A stop keeps the features of the last answer.
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	if got := te.get(sb.Name); !slices.Equal(got.Limited, want) {
		t.Fatalf("limited after a stop: %q, want %q", got.Limited, want)
	}
}
