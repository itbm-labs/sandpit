package openvmm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseHybridOK(t *testing.T) {
	good := map[string]uint32{
		"OK 0\n":          0,
		"OK 1024\n":       1024,
		"OK 4294967295\n": 4294967295,
		"OK 0000000001\n": 1,
	}
	for in, want := range good {
		got, err := parseHybridOK([]byte(in))
		if err != nil || got != want {
			t.Errorf("parseHybridOK(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "\n", "OK\n", "OK \n", "OK 1", "ok 1\n", "OK  1\n", "OK 1 \n", "OK -1\n", "OK +1\n",
		"OK 1\r\n", "OK 4294967296\n", "OK 00000000001\n", "OK 0x10\n", "ERR 1\n", " OK 1\n",
		"OK 1\nOK 2\n", "OK 1\x00\n", "OK " + strings.Repeat("1", 70) + "\n",
	} {
		if v, err := parseHybridOK([]byte(in)); !errors.Is(err, errHybridRefused) {
			t.Errorf("parseHybridOK(%q) = %d, %v; want errHybridRefused", in, v, err)
		}
	}
}

func TestReadHybridReply(t *testing.T) {
	// The read stops at the newline: the rest belongs to the guest.
	r := bytes.NewReader([]byte("OK 7\nguest data"))
	got, err := readHybridReply(r)
	if err != nil || string(got) != "OK 7\n" {
		t.Fatalf("readHybridReply = %q, %v", got, err)
	}
	if rest, _ := io.ReadAll(r); string(rest) != "guest data" {
		t.Errorf("rest %q", rest)
	}
	// An answer with no newline in maxHybridReply bytes is an error, and
	// the read stops there.
	r = bytes.NewReader(bytes.Repeat([]byte("x"), 1000))
	if _, err := readHybridReply(r); err == nil || errors.Is(err, errHybridRefused) {
		t.Errorf("long answer: %v", err)
	}
	if r.Len() != 1000-maxHybridReply {
		t.Errorf("read %d bytes", 1000-r.Len())
	}
	// An end before the newline is a refusal.
	if _, err := readHybridReply(strings.NewReader("OK 1")); !errors.Is(err, errHybridRefused) {
		t.Errorf("short answer: %v", err)
	}
	if _, err := readHybridReply(strings.NewReader("")); !errors.Is(err, errHybridRefused) {
		t.Errorf("no answer: %v", err)
	}
}

func FuzzParseHybridOK(f *testing.F) {
	for _, s := range []string{"OK 1024\n", "OK 0\n", "OK 4294967295\n", "OK 4294967296\n", "OK \n", "OK 1\r\n", "", "OK 1\nrest", "ERR\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		reply, err := readHybridReply(r)
		consumed := len(data) - r.Len()
		if consumed > maxHybridReply {
			t.Fatalf("read %d bytes, more than %d", consumed, maxHybridReply)
		}
		if err == nil {
			if len(reply) != consumed || reply[len(reply)-1] != '\n' || bytes.IndexByte(reply, '\n') != len(reply)-1 {
				t.Fatalf("reply %q after %d bytes", reply, consumed)
			}
		}
		v, err := parseHybridOK(data)
		if err != nil {
			if !errors.Is(err, errHybridRefused) {
				t.Fatalf("parseHybridOK(%q): %v", data, err)
			}
			return
		}
		// A good answer is "OK ", digits and one newline at the end.
		if len(data) > maxHybridReply || !bytes.HasPrefix(data, []byte("OK ")) || data[len(data)-1] != '\n' {
			t.Fatalf("parseHybridOK accepted %q", data)
		}
		digits := data[3 : len(data)-1]
		if len(digits) == 0 || len(digits) > 10 || strings.Trim(string(digits), "0123456789") != "" {
			t.Fatalf("parseHybridOK accepted %q", data)
		}
		if strings.TrimLeft(string(digits), "0") != strings.TrimLeft(formatUint(v), "0") {
			t.Fatalf("parseHybridOK(%q) = %d", data, v)
		}
	})
}

func formatUint(v uint32) string {
	var b [10]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			return string(b[i:])
		}
	}
}

// socketDir returns a new folder with a short path, for Unix sockets.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ovmm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// hybridServer serves the hybrid vsock socket at path with fn for each
// connection. fn gets the CONNECT line.
func hybridServer(t *testing.T, path string, fn func(c net.Conn, line string)) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, err := bufio.NewReader(io.LimitReader(c, 64)).ReadString('\n')
				if err != nil {
					return
				}
				fn(c, line)
			}()
		}
	}()
}

func TestDialHybrid(t *testing.T) {
	dir := socketDir(t)
	base := filepath.Join(dir, "vsock.sock")
	hybridServer(t, base, func(c net.Conn, line string) {
		switch line {
		case "CONNECT 1024\n":
			// The answer and the first guest bytes come in one write.
			_, _ = io.WriteString(c, "OK 5000\nhello from the guest\n")
			_, _ = io.Copy(c, c)
		case "CONNECT 1025\n":
			_, _ = io.WriteString(c, "OK 5000 extra\n")
		case "CONNECT 7\n":
			_, _ = io.WriteString(c, strings.Repeat("O", 200))
		case "CONNECT 8\n":
			time.Sleep(5 * time.Second)
		}
	})
	c, err := DialHybrid(context.Background(), base, 1024)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	if line, err := br.ReadString('\n'); err != nil || line != "hello from the guest\n" {
		t.Errorf("first guest line %q %v", line, err)
	}
	if _, err := io.WriteString(c, "echo\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := br.ReadString('\n'); err != nil || line != "echo\n" {
		t.Errorf("echo %q %v", line, err)
	}
	c.Close()

	// A bad answer, a long answer, a closed connection and no socket are
	// errors. An error does not quote the answer.
	for _, port := range []uint32{1025, 7, 9} {
		c, err := DialHybrid(context.Background(), base, port)
		if err == nil {
			c.Close()
			t.Errorf("port %d: no error", port)
			continue
		}
		if strings.Contains(err.Error(), "extra") || strings.Contains(err.Error(), "OOO") {
			t.Errorf("port %d: the error quotes the answer: %v", port, err)
		}
	}
	if _, err := DialHybrid(context.Background(), filepath.Join(dir, "none.sock"), 1024); err == nil {
		t.Error("no socket: no error")
	}

	// No answer in time.
	old := hybridTimeout
	hybridTimeout = 100 * time.Millisecond
	t.Cleanup(func() { hybridTimeout = old })
	start := time.Now()
	if _, err := DialHybrid(context.Background(), base, 8); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("slow answer: %v after %s", err, time.Since(start))
	}
	// A cancel stops the wait at once.
	hybridTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start = time.Now()
	if _, err := DialHybrid(ctx, base, 8); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("cancelled dial: %v after %s", err, time.Since(start))
	}
}
