package backend

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The review fields of Mount and Spec keep their JSON keys after a round
// trip, and are not in the JSON when they are not set.
func TestReviewFieldsJSON(t *testing.T) {
	spec := Spec{
		ID:     "0123456789ab",
		Mounts: []Mount{{Source: "/home/me/app", Destination: "/home/me/app", ReadOnly: true, Review: true}},
		ReviewPrune: []guestproto.ReviewPrune{
			{Path: "a.txt", Type: guestproto.ReviewFile, SHA256: "ab"},
			{Path: "l", Type: guestproto.ReviewSymlink, Link: "a.txt"},
		},
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		`{"source":"/home/me/app","destination":"/home/me/app","read_only":true,"review":true}`,
		`"review_prune":[{"path":"a.txt","type":"file","sha256":"ab"},{"path":"l","type":"symlink","link":"a.txt"}]`,
	} {
		if !strings.Contains(string(data), key) {
			t.Errorf("the JSON has no %s: %s", key, data)
		}
	}
	var back Spec
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, spec) {
		t.Fatalf("got %+v after a round trip, want %+v", back, spec)
	}

	data, err = json.Marshal(Spec{Mounts: []Mount{{Source: "/a", Destination: "/b"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"review"`, `"review_prune"`} {
		if strings.Contains(string(data), key) {
			t.Errorf("the JSON of a spec in direct mode has %s: %s", key, data)
		}
	}
}
