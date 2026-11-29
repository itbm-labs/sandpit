package sshagent

import (
	"bytes"
	"context"
	"io"
	"testing"
)

// frames joins agent messages into one stream.
func frames(msgs ...[]byte) []byte {
	var b []byte
	for _, m := range msgs {
		b = appendString(b, m)
	}
	return b
}

func FuzzAgentFrame(f *testing.F) {
	work := newEd25519(f, 1, "work")
	personal := newEd25519(f, 2, "personal")
	host := newEd25519(f, 8, "host")
	sid := bytes.Repeat([]byte{3}, 32)
	sign := func(k testKey, data []byte, flags uint32) []byte {
		return cat([]byte{msgSignRequest}, wireString(k.pub().Marshal()), wireString(data), []byte{byte(flags >> 24), byte(flags >> 16), byte(flags >> 8), byte(flags)})
	}
	ext := func(name string, contents []byte) []byte {
		return cat([]byte{msgExtension}, wireString([]byte(name)), contents)
	}
	f.Add(frames([]byte{msgRequestIdentities}))
	f.Add(frames(sign(work, []byte("data"), 0)))
	f.Add(frames(sign(work, userAuthData(sid, "git", work.pub(), nil), 4)))
	f.Add(frames(sign(personal, sshsigData("git", "sha512"), 0)))
	f.Add(frames(ext(ExtSessionBind, sessionBind(f, host, sid, false)), sign(work, userAuthData(sid, "git", work.pub(), nil), 0)))
	f.Add(frames(ext("query", nil)))
	f.Add(frames(cat([]byte{17}, wireString([]byte("ssh-ed25519")), wireString(work.pub().Marshal()))))
	f.Add(frames([]byte{19}, []byte{22, 0, 0, 0, 1, 'x'}, []byte{23, 0, 0, 0, 1, 'x'}))
	f.Add(frames([]byte{20}, []byte{21}, []byte{26}, []byte{1}, []byte{9}))
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 11})
	f.Add([]byte{0, 0, 0, 9, 13})

	f.Fuzz(func(t *testing.T, stream []byte) {
		up := &recorder{ExtendedAgent: newKeyring(t, work, personal), extResult: []byte{msgSuccess}}
		flt := NewFilter(context.Background(), up, Options{
			Keys:      []string{work.fp()},
			Confirmer: ConfirmFunc(func(_ context.Context, r SignRequest) (Answer, error) { return Answer{Allow: len(r.User)%2 == 0}, nil }),
			Grants:    &Grants{},
		})
		var out bytes.Buffer
		Serve(struct { //nolint:errcheck // Bad input gives an error. The test checks the effects.
			io.Reader
			io.Writer
		}{bytes.NewReader(stream), &out}, flt)

		// Each answer is a complete frame with a known message number.
		r := bytes.NewReader(out.Bytes())
		for r.Len() > 0 {
			ans, err := readFrame(r)
			if err != nil {
				t.Fatalf("bad answer frame: %v", err)
			}
			switch ans[0] {
			case msgFailure, msgSuccess, msgIdentitiesAnswer, msgSignResponse, msgExtensionFailure:
			default:
				t.Fatalf("answer type %d", ans[0])
			}
		}
		// Only list, sign and session-bind reach the host agent, and only
		// the selected key signs.
		for _, c := range up.callList() {
			if c != "list" && c != "sign" && c != "extension "+ExtSessionBind {
				t.Fatalf("upstream got %q", c)
			}
		}
		for _, b := range up.signed {
			if !bytes.Equal(b, work.pub().Marshal()) {
				t.Fatal("upstream signed with a key that is not selected")
			}
		}
		// The host agent still has its keys and is not locked.
		keys, err := up.ExtendedAgent.List()
		if err != nil || len(keys) != 2 {
			t.Fatalf("upstream has %d keys, %v", len(keys), err)
		}
	})
}
