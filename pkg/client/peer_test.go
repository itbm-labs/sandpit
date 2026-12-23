//go:build linux

package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// impostorUID is the user of the impostor daemon in the tests as root.
const impostorUID = 30033

// For the local daemon, the client refuses a runtime folder that another
// user can own or change, before it connects.
func TestSocketPathRefusesUnsafeRuntimeDir(t *testing.T) {
	base := t.TempDir()
	mine := filepath.Join(base, "mine")
	if err := os.Mkdir(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(mine, link); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SANDPIT_RUNTIME_DIR", mine)
	if s, err := SocketPath(""); err != nil || s != filepath.Join(mine, "sandpitd.sock") {
		t.Errorf("own folder: %q, %v", s, err)
	}
	for _, dir := range []string{link, open} {
		t.Setenv("SANDPIT_RUNTIME_DIR", dir)
		_, err := SocketPath("")
		var ue *paths.UnsafeDirError
		if !errors.As(err, &ue) {
			t.Errorf("%s: error %v, want an UnsafeDirError", dir, err)
		}
		if _, err := New(""); !errors.As(err, &ue) {
			t.Errorf("%s: New error %v", dir, err)
		}
	}
	// An explicit socket path is the choice of the user. The peer check
	// still applies when the client connects.
	t.Setenv("SANDPIT_RUNTIME_DIR", open)
	if s, err := SocketPath("unix://" + open + "/sandpitd.sock"); err != nil || s != open+"/sandpitd.sock" {
		t.Errorf("explicit host: %q, %v", s, err)
	}
}

// TestImpostorHelper is the impostor daemon of TestForeignDaemonRefused. It
// runs as another user, in a copy of the test binary.
func TestImpostorHelper(t *testing.T) {
	sock := os.Getenv("SANDPIT_TEST_IMPOSTOR_SOCKET")
	if sock == "" {
		t.Skip("only for TestForeignDaemonRefused")
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(sock, 0o666)
	_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Printf("REQUEST %s %s %s\n", r.Method, r.URL.Path, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
}

// A process of another user on the socket is not the daemon: the client
// sends it no request, so it gets no secret and no command.
func TestForeignDaemonRefused(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to run a process as another user")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The other user cannot read the build folder: copy the binary.
	binDir, err := os.MkdirTemp("", "spbin")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(binDir)
	if err := os.Chmod(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "client.test")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	// The impostor made the runtime folder first, as in /tmp/sandpit-<uid>.
	runDir, err := os.MkdirTemp("", "spimp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(runDir)
	if err := os.Chown(runDir, impostorUID, impostorUID); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(runDir, "sandpitd.sock")
	cmd := exec.Command(bin, "-test.run=^TestImpostorHelper$", "-test.v")
	cmd.Env = []string{"SANDPIT_TEST_IMPOSTOR_SOCKET=" + sock, "HOME=" + runDir}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: impostorUID, Gid: impostorUID}}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the impostor does not listen:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Check that the impostor answers a plain client, so that the refusal
	// below comes from the check.
	plain := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}}
	resp, err := plain.Get("http://sandpitd/v1/probe")
	if err != nil {
		t.Fatalf("the impostor does not answer: %v", err)
	}
	resp.Body.Close()

	c, err := New("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = c.Health(ctx)
	var fd *ForeignDaemonError
	if !errors.As(err, &fd) || !errors.Is(err, ErrUnreachable) || fd.UID != impostorUID {
		t.Fatalf("health: %v, want an UnreachableError with a ForeignDaemonError", err)
	}
	if _, err := c.PutSecret(ctx, "global", "anthropic", "sk-ant-VICTIM-SECRET"); err == nil {
		t.Fatal("the secret went to the impostor")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if s := out.String(); strings.Contains(s, "REQUEST GET /v1/system") || strings.Contains(s, "VICTIM") {
		t.Fatalf("the impostor got a request:\n%s", s)
	}
}
