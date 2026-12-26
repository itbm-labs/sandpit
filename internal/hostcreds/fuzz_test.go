package hostcreds

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

// FuzzParseHostsFile checks that Parse never panics, and that each file
// that it accepts has valid hosts and survives a write and a new read.
func FuzzParseHostsFile(f *testing.F) {
	f.Add([]byte("version: 1\ncurrent: prod\nhosts:\n- {name: prod, url: 'ssh://me@server', token: host/prod.token, scope: run}\n"))
	f.Add([]byte("version: 1\nhosts:\n- {name: edge, url: 'tcp://10.0.0.5:7443', tls: host/edge.tls}\n"))
	f.Add([]byte("version: 1\nhosts:\n- {name: home, url: 'https://h', token: host/home.token, headers: host/home.headers, header_names: [X-A]}\n"))
	f.Add([]byte("version: 1\nhosts: []\n"))
	f.Add([]byte(""))
	f.Add([]byte("version: 1\nhosts:\n- {name: a, url: 'ssh://s', token: host/b.token}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := Parse(data)
		if err != nil {
			return
		}
		names := map[string]bool{}
		for _, h := range file.Hosts {
			if err := checkHost(h); err != nil {
				t.Fatalf("Parse accepted a bad host %+v: %v", h, err)
			}
			names[h.Name] = true
		}
		if file.Current != "" && !names[file.Current] {
			t.Fatalf("Parse accepted current %q with no such host", file.Current)
		}
		out, err := yaml.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		again, err := Parse(out)
		if err != nil {
			t.Fatalf("Parse of the written file: %v\n%s", err, out)
		}
		if len(again.Hosts) != len(file.Hosts) || again.Current != file.Current {
			t.Fatalf("the written file differs: %+v and %+v", file, again)
		}
	})
}
