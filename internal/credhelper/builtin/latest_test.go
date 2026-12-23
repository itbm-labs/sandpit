package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/credhelper"
)

// The TestLatest tests run the helpers against the real tools. The
// workflow helpers-latest.yml installs the latest version of each tool
// and runs them each week, so that a change of the output or of the error
// texts of a tool shows. The vault test uses a dev server and the aws
// test uses a moto server. The other tools have no local server, so their
// tests check the answers with no login.

// envLatest turns on the TestLatest tests.
const envLatest = "SANDPIT_HELPERS_LATEST"

// needLatest skips the test when envLatest is not "1", and fails it when
// a tool is not installed.
func needLatest(t *testing.T, tools ...string) {
	t.Helper()
	if os.Getenv(envLatest) != "1" {
		t.Skipf("set %s=1 to test the helpers against the real tools", envLatest)
	}
	for _, name := range tools {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("%s is not installed: %v", name, err)
		}
	}
}

// latestEnv returns the environment of a helper: the PATH of the test, a
// new home folder and extra.
func latestEnv(t *testing.T, extra ...string) (home string, env []string) {
	t.Helper()
	home = t.TempDir()
	return home, append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, extra...)
}

// freePort returns a free TCP port of 127.0.0.1.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// startServer starts a server program and stops it at the end of the
// test. ready must return true when the server is ready.
func startServer(t *testing.T, env []string, ready func() bool, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = env
	log, err := os.Create(filepath.Join(t.TempDir(), "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = log.Close()
	})
	deadline := time.Now().Add(60 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			out, _ := os.ReadFile(log.Name())
			t.Fatalf("%s is not ready:\n%s", name, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// runTool runs a tool for the set-up of a test and returns its stdout.
func runTool(t *testing.T, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("%s %q: %v\n%s", name, args, err, stderr)
	}
	return string(out)
}

// wantValue runs the verb get and checks the value.
func wantValue(t *testing.T, h *Helper, env []string, key, want string) {
	t.Helper()
	a := runHelper(context.Background(), h, verbGet, getRequest(key), env)
	if a.code != exitOK {
		t.Fatalf("get %q: exit %d, stderr %q", key, a.code, a.stderr)
	}
	v, err := credhelper.ParseGetOutput([]byte(a.stdout))
	if err != nil {
		t.Fatal(err)
	}
	if string(v.Data) != want {
		t.Errorf("get %q: value %q, want %q", key, v.Data, want)
	}
}

// wantCode runs a verb and checks the exit code. The error text must not
// have the key.
func wantCode(t *testing.T, h *Helper, env []string, verb, key string, want int) {
	t.Helper()
	req := ""
	if verb == verbGet {
		req = getRequest(key)
	}
	a := runHelper(context.Background(), h, verb, req, env)
	if a.code != want {
		t.Errorf("%s %q: exit %d, want %d; stderr %q", verb, key, a.code, want, a.stderr)
	}
	t.Logf("%s %q: exit %d, stderr %q", verb, key, a.code, a.stderr)
	if key != "" && strings.Contains(a.stderr, key) {
		t.Errorf("stderr %q has the key", a.stderr)
	}
}

// wantKeys runs the verb list and checks that the keys have want.
func wantKeys(t *testing.T, h *Helper, env []string, want ...string) {
	t.Helper()
	a := runHelper(context.Background(), h, verbList, "", env)
	if a.code != exitOK {
		t.Fatalf("list: exit %d, stderr %q", a.code, a.stderr)
	}
	keys, err := credhelper.ParseListOutput([]byte(a.stdout))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if !slices.ContainsFunc(keys, func(k credhelper.Key) bool { return k.Key == w }) {
			t.Errorf("list has no %q: %+v", w, keys)
		}
	}
}

func TestLatestVault(t *testing.T) {
	needLatest(t, "vault")
	port := freePort(t)
	addr := "http://127.0.0.1:" + port
	const token = "sandpit-test-root"
	home, env := latestEnv(t, "VAULT_ADDR="+addr, "VAULT_TOKEN="+token)
	startServer(t, env, func() bool {
		cmd := exec.Command("vault", "status")
		cmd.Env = env
		return cmd.Run() == nil
	}, "vault", "server", "-dev", "-dev-root-token-id="+token, "-dev-listen-address=127.0.0.1:"+port)
	runTool(t, env, "vault", "kv", "put", "-mount=secret", "app/db", "password=s3cr3t-latest", "user=admin")

	wantValue(t, Vault, env, "secret/app/db#password", "s3cr3t-latest")
	wantCode(t, Vault, env, verbGet, "secret/app/db#nope", exitNotFound)
	wantCode(t, Vault, env, verbGet, "secret/app/nope#password", exitNotFound)
	wantKeys(t, Vault, env, "secret/app/db")
	badToken := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "VAULT_ADDR=" + addr, "VAULT_TOKEN=bad"}
	wantCode(t, Vault, badToken, verbGet, "secret/app/db#password", exitNeedsLogin)
	noServer := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "VAULT_ADDR=http://127.0.0.1:1", "VAULT_TOKEN=" + token}
	wantCode(t, Vault, noServer, verbGet, "secret/app/db#password", exitFailed)
}

func TestLatestAWS(t *testing.T) {
	needLatest(t, "aws", "moto_server")
	port := freePort(t)
	endpoint := "http://127.0.0.1:" + port
	home, env := latestEnv(t, "AWS_ENDPOINT_URL="+endpoint, "AWS_EC2_METADATA_DISABLED=true")
	awsDir := filepath.Join(home, ".aws")
	if err := os.MkdirAll(awsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(awsDir, "credentials"),
		[]byte("[default]\naws_access_key_id = testing\naws_secret_access_key = testing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(awsDir, "config"), []byte("[default]\nregion = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startServer(t, env, func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	}, "moto_server", "-H", "127.0.0.1", "-p", port)

	out := runTool(t, env, "aws", "secretsmanager", "create-secret", "--name=latest/plain",
		"--secret-string=s3cr\"et-latest", "--output=json")
	var created struct{ ARN string }
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.ARN == "" {
		t.Fatalf("create-secret: %q %v", out, err)
	}
	runTool(t, env, "aws", "secretsmanager", "create-secret", "--name=latest/json",
		`--secret-string={"api_key":"k-latest","n":7}`, "--output=json")
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(bin, []byte("binary-latest"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTool(t, env, "aws", "secretsmanager", "create-secret", "--name=latest/bin",
		"--secret-binary=fileb://"+bin, "--output=json")

	wantValue(t, AWS, env, "latest/plain", "s3cr\"et-latest")
	wantValue(t, AWS, env, created.ARN, "s3cr\"et-latest")
	wantValue(t, AWS, env, "latest/json#api_key", "k-latest")
	wantValue(t, AWS, env, "latest/json#n", "7")
	wantValue(t, AWS, env, "latest/bin", "binary-latest")
	wantCode(t, AWS, env, verbGet, "latest/nope", exitNotFound)
	wantCode(t, AWS, env, verbGet, "latest/json#nope", exitNotFound)
	wantKeys(t, AWS, env, "latest/plain", "latest/json", "latest/bin")
	_, noCredentials := latestEnv(t, "AWS_ENDPOINT_URL="+endpoint, "AWS_EC2_METADATA_DISABLED=true", "AWS_DEFAULT_REGION=us-east-1")
	wantCode(t, AWS, noCredentials, verbGet, "latest/plain", exitNeedsLogin)
}

func TestLatestOnePassword(t *testing.T) {
	needLatest(t, "op")
	_, env := latestEnv(t)
	wantCode(t, OnePassword, env, verbGet, "op://Private/GitHub/token", exitNeedsLogin)
	wantCode(t, OnePassword, env, verbList, "", exitBadRequest)
	_, badToken := latestEnv(t, "OP_SERVICE_ACCOUNT_TOKEN=ops_bad")
	wantCode(t, OnePassword, badToken, verbGet, "op://Private/GitHub/token", exitNeedsLogin)
}

func TestLatestGCP(t *testing.T) {
	needLatest(t, "gcloud")
	_, env := latestEnv(t)
	wantCode(t, GCP, env, verbGet, "projects/sandpit-test/secrets/tok", exitNeedsLogin)
	wantCode(t, GCP, env, verbGet, "projects/sandpit-test/locations/europe-west2/secrets/tok/versions/2", exitNeedsLogin)
	wantCode(t, GCP, env, verbList, "", exitFailed)
	_, withProject := latestEnv(t, "CLOUDSDK_CORE_PROJECT=sandpit-test")
	wantCode(t, GCP, withProject, verbList, "", exitNeedsLogin)
}

func TestLatestAzure(t *testing.T) {
	needLatest(t, "az")
	_, env := latestEnv(t)
	wantCode(t, Azure, env, verbGet, "sandpit-test/tok", exitNeedsLogin)
	wantCode(t, Azure, env, verbList, "", exitNeedsLogin)
}
