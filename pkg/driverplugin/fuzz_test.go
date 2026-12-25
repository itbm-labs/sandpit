package driverplugin

import (
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

// FuzzSpecFromProto checks the conversion of the Spec of a request on the
// plug-in side. The input is the wire form of a Spec. specFromProto must
// not panic, and a spec that it takes must be valid and must survive a
// round trip.
func FuzzSpecFromProto(f *testing.F) {
	good, err := proto.Marshal(mustSpecProtoF(f, testSpec()))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	minimal, _ := proto.Marshal(&driverpb.Spec{Id: testID, Name: "a"})
	f.Add(minimal)
	f.Add([]byte{})
	if b, err := proto.Marshal(&driverpb.Spec{Id: testID, Name: "a", Mounts: []*driverpb.Mount{{Destination: "/../x"}}}); err == nil {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var p driverpb.Spec
		if err := proto.Unmarshal(data, &p); err != nil {
			return
		}
		s, err := specFromProto(&p)
		if err != nil {
			return
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("specFromProto took a spec that is not valid: %v", err)
		}
		p2, err := specToProto(s)
		if err != nil {
			t.Fatalf("specToProto refused a spec that specFromProto took: %v", err)
		}
		s2, err := specFromProto(p2)
		if err != nil {
			t.Fatalf("the round trip failed: %v", err)
		}
		if !reflect.DeepEqual(s, s2) {
			t.Fatalf("the round trip changed the spec:\n%+v\n%+v", s, s2)
		}
	})
}

func mustSpecProtoF(f *testing.F, s *Spec) *driverpb.Spec {
	f.Helper()
	p, err := specToProto(s)
	if err != nil {
		f.Fatal(err)
	}
	return p
}

// FuzzReplyFromProto checks the conversion of the replies of a plug-in on
// the daemon side. The first byte selects the reply type, and the rest is
// its wire form. The conversion must not panic, and each text that it
// gives must be clean and within its limit.
func FuzzReplyFromProto(f *testing.F) {
	add := func(kind byte, m proto.Message) {
		b, err := proto.Marshal(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(append([]byte{kind}, b...))
	}
	add(0, &driverpb.InfoResponse{Protocol: ProtocolVersion, Kind: "microvm", Capabilities: []string{"disk_build", "base_disk"}, Version: "1.0\n"})
	add(1, &driverpb.CheckResponse{Available: true, Reason: "r\x1b", Limited: []string{"a"}, Details: map[string]string{"k": "v\u202e"}})
	add(2, &driverpb.StatusResponse{State: driverpb.State_STATE_RUNNING, HelperPid: 1, GuestPid: 2, StartedAtUnixNano: 1, Message: "m\r"})
	add(3, &driverpb.EndpointsResponse{HelperSocket: "/run/a/helper.sock", GuestSocket: "/run/a/agent.sock"})
	add(4, &driverpb.ExportStats{Entries: 1, Bytes: 2, Skipped: []string{"/a\x00b"}})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		kind, data := data[0]%5, data[1:]
		switch kind {
		case 0:
			var r driverpb.InfoResponse
			if proto.Unmarshal(data, &r) != nil {
				return
			}
			info, err := infoFromProto(&r)
			if err != nil {
				return
			}
			checkClean(t, info.Version, maxVersion)
			if !validWord(string(info.Kind)) || len(info.Capabilities) > MaxCapabilities {
				t.Fatalf("infoFromProto took %+v", info)
			}
			for _, c := range info.Capabilities {
				if !validWord(string(c)) {
					t.Fatalf("infoFromProto took the capability %q", c)
				}
			}
		case 1:
			var r driverpb.CheckResponse
			if proto.Unmarshal(data, &r) != nil {
				return
			}
			c := checkFromProto(&r)
			checkClean(t, c.Reason, MaxText)
			if len(c.Limited) > MaxLimited || len(c.Details) > MaxDetails {
				t.Fatalf("checkFromProto gave %d limited and %d details", len(c.Limited), len(c.Details))
			}
			for _, l := range c.Limited {
				checkClean(t, l, maxWord)
			}
			for k, v := range c.Details {
				checkClean(t, k, maxWord)
				checkClean(t, v, MaxText)
			}
		case 2:
			var r driverpb.StatusResponse
			if proto.Unmarshal(data, &r) != nil {
				return
			}
			s, err := statusFromProto(&r)
			if err != nil {
				return
			}
			checkClean(t, s.Message, MaxText)
			if s.State != StateRunning && s.State != StateStopped || s.HelperPID < 0 || s.GuestPID < 0 {
				t.Fatalf("statusFromProto took %+v", s)
			}
		case 3:
			var r driverpb.EndpointsResponse
			if proto.Unmarshal(data, &r) != nil {
				return
			}
			e, err := endpointsFromProto(&r)
			if err != nil {
				return
			}
			for _, p := range []string{e.HelperSocket, e.GuestSocket} {
				if checkHostPath("socket", p, false) != nil {
					t.Fatalf("endpointsFromProto took %q", p)
				}
				checkClean(t, p, MaxPath)
			}
		case 4:
			var r driverpb.ExportStats
			if proto.Unmarshal(data, &r) != nil {
				return
			}
			st, err := statsFromProto(&r)
			if err != nil {
				return
			}
			if st.Entries < 0 || st.Bytes < 0 || len(st.Skipped) > MaxSkipped {
				t.Fatalf("statsFromProto took %+v", st)
			}
			for _, s := range st.Skipped {
				checkClean(t, s, MaxPath)
			}
		}
	})
}

// checkClean fails unless s is clean text of at most max bytes.
func checkClean(t *testing.T, s string, max int) {
	t.Helper()
	if len(s) > max || !utf8.ValidString(s) {
		t.Fatalf("the text %q has %d bytes (limit %d) or is not UTF-8", s, len(s), max)
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == ' ' || r == ' ' || unicode.Is(unicode.Bidi_Control, r)
	}) >= 0 {
		t.Fatalf("the text %q has a control character", s)
	}
}
