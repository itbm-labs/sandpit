package daemon

import (
	"net/url"
	"strings"
	"testing"
)

// macProxyText is the output of "scutil --proxy" with a proxy for each
// scheme, exceptions, and the settings of one interface.
const macProxyText = `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
    2 : intranet.example.com
    3 : fd00::/8
  }
  ExcludeSimpleHostnames : 1
  FTPPassive : 1
  HTTPEnable : 1
  HTTPPort : 8080
  HTTPProxy : web.example.com
  HTTPSEnable : 1
  HTTPSPort : 3128
  HTTPSProxy : secure.example.com
  HTTPSUser : zoe
  SOCKSEnable : 0
  SOCKSPort : 1080
  SOCKSProxy : old.example.com
  __SCOPED__ : <dictionary> {
    en0 : <dictionary> {
      ExceptionsList : <array> {
        0 : *
      }
      HTTPSEnable : 1
      HTTPSPort : 1
      HTTPSProxy : wrong.example.com
    }
  }
}
`

func TestParseMacProxy(t *testing.T) {
	check := func(name, text string, script bool, want map[string]string) {
		t.Helper()
		s := parseMacProxy(text)
		if s.script != script {
			t.Errorf("%s: script %v, want %v", name, s.script, script)
		}
		for raw, w := range want {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if p := s.proxy.proxyFor(u); p != nil {
				got = p.String()
			}
			if got != w {
				t.Errorf("%s: %s: proxy %q, want %q", name, raw, got, w)
			}
		}
	}
	check("all", macProxyText, false, map[string]string{
		"https://api.example.com/":      "http://secure.example.com:3128",
		"http://api.example.com/":       "http://web.example.com:8080",
		"https://printer.local/":        "",
		"https://intranet.example.com/": "",
		"https://169.254.7.7/":          "",
		"https://[fd00::1]/":            "",
		"https://wiki/":                 "",
		"https://localhost/":            "",
	})
	check("SOCKS", "<dictionary> {\n  SOCKSEnable : 1\n  SOCKSPort : 1080\n  SOCKSProxy : s.example.com\n}\n", false,
		map[string]string{"https://api.example.com/": "socks5h://s.example.com:1080", "http://api.example.com/": "socks5h://s.example.com:1080"})
	check("script", "<dictionary> {\n  ProxyAutoConfigEnable : 1\n  ProxyAutoConfigURLString : http://wpad.example.com/proxy.pac\n}\n", true,
		map[string]string{"https://api.example.com/": ""})
	check("off", "<dictionary> {\n  HTTPSEnable : 0\n  HTTPSPort : 3128\n  HTTPSProxy : secure.example.com\n}\n", false,
		map[string]string{"https://api.example.com/": ""})
	for _, bad := range []string{"", "}\n}\n", "No such file", "<dictionary> {\n  HTTPSEnable : 1\n  HTTPSPort : 99999\n  HTTPSProxy : x\n}",
		"<dictionary> {\n  HTTPSEnable : 1\n  HTTPSPort : 1\n  HTTPSProxy : a@b\n}", strings.Repeat("<dictionary> {\n", 9000)} {
		check("bad text", bad, false, map[string]string{"https://api.example.com/": ""})
	}
}

// FuzzParseMacProxy checks that no text makes the parser panic, and that
// each proxy it gives has a host and a port.
func FuzzParseMacProxy(f *testing.F) {
	f.Add(macProxyText, "https://a.example.com/")
	f.Add("<dictionary> {\n  SOCKSEnable : 1\n  SOCKSPort : 1\n  SOCKSProxy : [::1]\n}", "http://10.0.0.1:80/x")
	f.Add("{\n}\n}\nExceptionsList : {\n 0 : */8", "https://[fd00::1]/")
	f.Fuzz(func(t *testing.T, text, target string) {
		s := parseMacProxy(text)
		u, err := url.Parse(target)
		if err != nil {
			return
		}
		if p := s.proxy.proxyFor(u); p != nil && (p.Hostname() == "" || p.Port() == "" || p.User != nil) {
			t.Fatalf("proxy %q", p)
		}
	})
}
