package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"aead.dev/minisign"
	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The organisation policy commands. "policy org show" and "policy org
// reload" talk to the daemon. "policy org verify", "keygen" and "sign" work
// on files only, so an administrator can use them on a computer with no
// daemon. No command writes a secret key or a password to the output, to
// the log or to an error.

// orgAdminHint is the hint of a change that the organisation policy does
// not allow. The daemon gives the same hint.
const orgAdminHint = "Ask your administrator. Run: sandpit policy org show"

// Default file names of "policy org keygen" and "policy org sign".
const (
	defaultOrgPublicKey = "org-policy.pub"
	defaultOrgSecretKey = "org-policy.key"
)

// maxPasswordFile is the largest password file in bytes.
const maxPasswordFile = 1 << 10

func (a *app) policyOrgCmd() *cobra.Command {
	cmd := groupCmd("org", "Show, check and sign the organisation policy")
	cmd.Long = `Org works with the organisation policy: a policy bundle that an administrator
signs and puts in a system folder. Local rules and settings cannot widen it.

Show and reload ask the daemon. Verify, keygen and sign work on files, so an
administrator can use them on a computer with no daemon. See
docs/org-policy.md.`
	cmd.AddCommand(a.policyOrgShowCmd(), a.policyOrgVerifyCmd(), a.policyOrgKeygenCmd(), a.policyOrgSignCmd(), a.policyOrgReloadCmd())
	return cmd
}

func (a *app) policyOrgShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Show the organisation policy that the daemon applies",
		Long: `Show prints the state of the organisation policy, its locked rules and the
limits that it puts on your settings.

The state is none (no organisation policy), active, invalid or expired.
With invalid or expired, the daemon fails closed: it refuses new sandboxes
and denies all network traffic of the running sandboxes.`,
		Example: `  sandpit policy org show
  sandpit --format json policy org show`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			org, err := c.OrgPolicy(cmd.Context())
			if err != nil {
				return err
			}
			return a.printOrgPolicy(org)
		},
	}
}

func (a *app) policyOrgReloadCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reload",
		Short: "Make the daemon read the organisation policy again",
		Long: `Reload makes the daemon read and check the organisation policy bundle now,
and prints the new state. The daemon also reads the bundle when a file
changes, every 30 seconds and on SIGHUP. Reload needs the admin scope.

The exit code is 1 when the new bundle is not valid or expired.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			org, err := c.ReloadOrgPolicy(cmd.Context())
			if err != nil {
				return err
			}
			if err := a.printOrgPolicy(org); err != nil {
				return err
			}
			if org.State == api.OrgPolicyStateInvalid || org.State == api.OrgPolicyStateExpired {
				return &exitError{code: exitFailed}
			}
			return nil
		},
	}
}

// printOrgPolicy prints the organisation policy of the daemon. Each text of
// the bundle is untrusted, so the table cleans it.
func (a *app) printOrgPolicy(org *api.OrgPolicy) error {
	if a.jsonOut() {
		return a.printJSON(org)
	}
	t := newTable(a.out)
	t.row("State:", string(org.State))
	t.row("Folder:", org.Dir)
	if org.State == api.OrgPolicyStateNone {
		if err := t.flush(); err != nil {
			return err
		}
		_, err := fmt.Fprintln(a.out, "\nThis host has no organisation policy.")
		return err
	}
	if n := str(org.Name); n != "" {
		t.row("Name:", n)
	}
	if org.Serial != nil {
		t.row("Serial:", strconv.FormatInt(*org.Serial, 10))
	}
	if org.Issued != nil {
		t.row("Issued:", org.Issued.UTC().Format(time.RFC3339))
	}
	if org.Expires != nil {
		t.row("Expires:", org.Expires.UTC().Format(time.RFC3339))
	}
	if k := str(org.KeyId); k != "" {
		t.row("Key ID:", k)
	}
	if e := str(org.Error); e != "" {
		t.row("Error:", oneLine(e))
	}
	if org.State == api.OrgPolicyStateActive {
		mode := "closed (a host needs an allow rule of the organisation policy)"
		if org.Mode != nil && *org.Mode == api.OrgPolicyModeOpen {
			mode = "open (your rules also apply)"
		}
		t.row("Mode:", mode)
		switch {
		case org.Preset != nil:
			t.row("Preset:", string(*org.Preset)+" (set by the organisation policy)")
		case org.MaxPreset != nil:
			t.row("Preset:", "up to "+string(*org.MaxPreset))
		default:
			t.row("Preset:", "your choice")
		}
		t.row("Approvals:", orgSwitchText(org.Approvals))
		if org.DecisionHooks != nil {
			t.row("Decision hooks:", strconv.Itoa(*org.DecisionHooks))
		}
		orgConstraintRows(t, org.Constraints)
	}
	if err := t.flush(); err != nil {
		return err
	}
	switch org.State {
	case api.OrgPolicyStateInvalid, api.OrgPolicyStateExpired:
		_, err := fmt.Fprintln(a.out, "\nSandpit fails closed: it refuses new sandboxes and denies all network traffic.\nAsk your administrator for a valid bundle.")
		return err
	case api.OrgPolicyStateActive:
		if org.Expires != nil && time.Until(*org.Expires) < orgpolicy.ExpiryWarning {
			a.warnf("the organisation policy expires on %s. Ask your administrator for a new bundle.", org.Expires.UTC().Format(time.RFC3339))
		}
	}
	if org.Rules == nil {
		return nil
	}
	fmt.Fprintf(a.out, "\nLocked rules (%d):\n", len(*org.Rules))
	if len(*org.Rules) == 0 {
		return nil
	}
	rt := newTable(a.out, "ID", "DECISION", "KIND", "HOSTS", "METHODS", "PATHS")
	for _, r := range *org.Rules {
		rt.row(r.Id, string(r.Decision), string(r.Kind), strings.Join(r.Hosts, ","), join(r.Methods), join(r.Paths))
	}
	return rt.flush()
}

// orgSwitchText describes a switch of the organisation policy. A switch
// that is not there allows the feature.
func orgSwitchText(s *api.OrgSwitch) string {
	if s != nil && *s == api.OrgSwitchOff {
		return "off (the organisation policy turns it off)"
	}
	return "allowed"
}

// orgListText describes a list limit of the organisation policy. A list
// that is not there, or that is empty, has no limit.
func orgListText(p *[]string) string {
	if p == nil || len(*p) == 0 {
		return "all"
	}
	return strings.Join(*p, ", ")
}

// orgConstraintRows adds the limits of the organisation policy to t.
func orgConstraintRows(t *table, c *api.OrgConstraints) {
	if c == nil {
		return
	}
	t.row("Backends:", orgListText(c.Backends))
	t.row("Workspace modes:", orgListText(c.WorkspaceModes))
	t.row("SSH agent:", orgSwitchText(c.SshAgent))
	t.row("Browser shim:", orgSwitchText(c.BrowserShim))
	t.row("Docker:", orgSwitchText(c.Docker))
	t.row("Display:", orgSwitchText(c.Display))
	t.row("Driver plug-ins:", orgSwitchText(c.Plugins))
	t.row("Mirror host credentials:", orgSwitchText(c.MirrorHostCredentials))
	t.row("Credential helpers:", orgListText(c.Helpers))
	t.row("Secrets from the environment:", orgSwitchText(c.ImportEnv))
	// An empty kits_allowed list means no kit; a list that is not there
	// means all kits.
	kits := "all"
	if c.KitsAllowed != nil {
		kits = "none"
		if len(*c.KitsAllowed) > 0 {
			kits = strings.Join(*c.KitsAllowed, ", ")
		}
	}
	t.row("Kits:", kits)
	if d := strs(c.DeniedKitCapabilities); len(d) > 0 {
		t.row("Denied kit capabilities:", strings.Join(d, ", "))
	}
	if s := strs(c.SignedImages); len(s) > 0 {
		t.row("Images that need a signature:", strings.Join(s, ", "))
	}
	if s := strs(c.Sinks); len(s) > 0 {
		t.row("Event sinks:", strings.Join(s, ", "))
	}
}

// checkImportEnv refuses "secret import-env" when the organisation policy
// does not allow secrets from environment variables. The daemon cannot tell
// where a secret value comes from, so the CLI checks. A daemon with no
// organisation policy endpoint has no organisation policy.
func (a *app) checkImportEnv(ctx context.Context, c *client.Client) error {
	org, err := c.OrgPolicy(ctx)
	if err != nil {
		if client.IsNotFound(err) || client.IsNotImplemented(err) {
			return nil
		}
		return err
	}
	switch org.State {
	case api.OrgPolicyStateInvalid, api.OrgPolicyStateExpired:
		return &sandpitError{msg: "the organisation policy is not valid or expired, so Sandpit does not import secrets from the environment", hint: orgAdminHint}
	case api.OrgPolicyStateActive:
		if c := org.Constraints; c != nil && c.ImportEnv != nil && *c.ImportEnv == api.OrgSwitchOff {
			return &sandpitError{msg: "the organisation policy does not allow secrets from environment variables", hint: orgAdminHint}
		}
	}
	return nil
}

// orgBanner returns one line about the organisation policy for "policy
// ls", or "" when the host has none or the daemon cannot tell.
func orgBanner(ctx context.Context, c *client.Client) string {
	org, err := c.OrgPolicy(ctx)
	if err != nil || org.State == api.OrgPolicyStateNone {
		return ""
	}
	switch org.State {
	case api.OrgPolicyStateActive:
		mode := "closed"
		if org.Mode != nil && *org.Mode == api.OrgPolicyModeOpen {
			mode = "open"
		}
		var serial int64
		if org.Serial != nil {
			serial = *org.Serial
		}
		return fmt.Sprintf("Organisation policy: %s (serial %d, %s mode). You cannot change or remove a locked rule.", clean(str(org.Name)), serial, mode)
	default:
		return fmt.Sprintf("Organisation policy: %s. Sandpit denies all network traffic. Run: sandpit policy org show", clean(string(org.State)))
	}
}

func (a *app) policyOrgVerifyCmd() *cobra.Command {
	var noOwnerCheck bool
	cmd := &cobra.Command{
		Use:   "verify [DIR]",
		Short: "Check an organisation policy bundle",
		Long: `Verify checks the bundle in the folder DIR, as the daemon does: the files, the
signature with the keys in DIR/keys, the trusted comment, the document and
the dates. The default folder is the organisation policy folder of this
system.

The daemon reads only a folder that belongs to an administrator. Verify does
the same owner check. To check a bundle before you deploy it, use
--no-owner-check.

Verify does not compare the serial with an earlier bundle. The daemon refuses
a bundle with a lower serial than the last valid bundle.

The exit code is 0 for a valid bundle, and for no bundle in the default
folder. It is 1 for a bundle that is not valid or expired, and for a folder
DIR with no bundle.`,
		Example: `  sandpit policy org verify
  sandpit policy org verify --no-owner-check ./bundle`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return usagef(cmd, "%s takes at most one folder", cmd.CommandPath())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, given := paths.OrgPolicyDir(), false
			if len(args) == 1 {
				p, err := a.absPath(args[0])
				if err != nil {
					return err
				}
				dir, given = p, true
			}
			now := time.Now()
			var st orgpolicy.Status
			if noOwnerCheck {
				st = verifyOrgFolder(dir, now)
			} else {
				_, st = orgpolicy.Load(dir, now)
			}
			if a.jsonOut() {
				if err := a.printJSON(st); err != nil {
					return err
				}
			} else {
				a.printOrgStatus(st, now)
			}
			switch {
			case st.State == orgpolicy.StateActive:
				return nil
			case st.State == orgpolicy.StateNone && !given:
				return nil
			}
			return &exitError{code: exitFailed}
		},
	}
	cmd.Flags().BoolVar(&noOwnerCheck, "no-owner-check", false, "do not check the owner and the mode of the files (for a bundle before you deploy it)")
	return cmd
}

// printOrgStatus prints the result of "policy org verify".
func (a *app) printOrgStatus(st orgpolicy.Status, now time.Time) {
	switch st.State {
	case orgpolicy.StateNone:
		fmt.Fprintf(a.out, "%s has no organisation policy bundle.\n", clean(st.Dir))
		return
	case orgpolicy.StateActive:
		fmt.Fprintln(a.out, "The bundle is valid.")
	case orgpolicy.StateExpired:
		fmt.Fprintln(a.out, "The bundle is valid, but it expired.")
	default:
		fmt.Fprintln(a.out, "The bundle is not valid.")
	}
	t := newTable(a.out)
	t.row("Folder:", st.Dir)
	if st.Name != "" {
		t.row("Name:", st.Name)
		t.row("Serial:", strconv.FormatInt(st.Serial, 10))
		t.row("Issued:", st.Issued.UTC().Format(time.RFC3339))
		t.row("Expires:", st.Expires.UTC().Format(time.RFC3339))
		t.row("Key ID:", st.KeyID)
		t.row("Digest:", st.Digest)
	}
	if st.Error != "" {
		t.row("Error:", oneLine(st.Error))
	}
	_ = t.flush()
	if st.ExpiresSoon(now) {
		a.warnf("the bundle expires on %s, in less than 7 days.", st.Expires.UTC().Format(time.RFC3339))
	}
}

// verifyOrgFolder checks the bundle in dir as orgpolicy.Load does, but with
// no owner check. It reads each file with the size limit of the daemon.
func verifyOrgFolder(dir string, now time.Time) orgpolicy.Status {
	st := orgpolicy.Status{State: orgpolicy.StateNone, Dir: dir}
	invalid := func(err error) orgpolicy.Status {
		st.State = orgpolicy.StateInvalid
		st.Error = oneLine(err.Error())
		return st
	}
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return st
	case err != nil:
		return invalid(fmt.Errorf("read the folder: %s", pathErrText(err)))
	case !fi.IsDir():
		return invalid(fmt.Errorf("%s is not a folder", dir))
	}
	doc, docErr := readOrgPart(filepath.Join(dir, orgpolicy.PolicyFile), orgpolicy.MaxDocument)
	sig, sigErr := readOrgPart(filepath.Join(dir, orgpolicy.SignatureFile), orgpolicy.MaxSignature)
	keys, keysErr := readOrgKeys(filepath.Join(dir, orgpolicy.KeysDir))
	if errors.Is(docErr, fs.ErrNotExist) && errors.Is(sigErr, fs.ErrNotExist) && errors.Is(keysErr, fs.ErrNotExist) {
		return st
	}
	for _, err := range []error{docErr, sigErr, keysErr} {
		if err != nil {
			return invalid(err)
		}
	}
	b, err := orgpolicy.VerifyBundle(doc, sig, keys, now)
	if b == nil {
		return invalid(err)
	}
	m := b.Doc.Metadata
	st = orgpolicy.Status{
		State: orgpolicy.StateActive, Dir: dir, Name: m.Name, Serial: m.Serial,
		Issued: m.Issued, Expires: m.Expires, KeyID: b.KeyID, Digest: b.Digest,
	}
	if err != nil {
		st.State = orgpolicy.StateExpired
		st.Error = oneLine(err.Error())
	}
	return st
}

// orgPartError is the error of a missing or unreadable file of a bundle.
// It wraps the error of the file system, so that errors.Is works.
type orgPartError struct {
	name string
	err  error
}

func (e *orgPartError) Error() string {
	if errors.Is(e.err, fs.ErrNotExist) {
		return e.name + " is missing"
	}
	return "read " + e.name + ": " + pathErrText(e.err)
}

func (e *orgPartError) Unwrap() error { return e.err }

// readOrgPart reads one regular file of a bundle, at most limit bytes.
func readOrgPart(path string, limit int64) ([]byte, error) {
	return readOrgFile(path, limit, false)
}

// readOrgFile reads the file path, at most limit bytes. The file must be a
// regular file, or a pipe when pipe is true: for example the pipe of the
// shell form <(command) for a password.
func readOrgFile(path string, limit int64, pipe bool) ([]byte, error) {
	name := filepath.Base(path)
	f, err := os.Open(path)
	if err != nil {
		return nil, &orgPartError{name: name, err: err}
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, &orgPartError{name: name, err: err}
	}
	if !fi.Mode().IsRegular() && !(pipe && fi.Mode()&fs.ModeNamedPipe != 0) {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, &orgPartError{name: name, err: err}
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s has more than %d bytes", name, limit)
	}
	return data, nil
}

// readOrgKeys reads the trusted public keys in the keys folder of a
// bundle: each file *.pub, at most orgpolicy.MaxKeys.
func readOrgKeys(kdir string) ([]orgpolicy.PublicKey, error) {
	entries, err := os.ReadDir(kdir)
	if err != nil {
		return nil, &orgPartError{name: orgpolicy.KeysDir, err: err}
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasSuffix(strings.ToLower(n), orgpolicy.KeySuffix) && !strings.HasPrefix(n, ".") && len(n) > len(orgpolicy.KeySuffix) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("the folder %s has no key file (*%s)", orgpolicy.KeysDir, orgpolicy.KeySuffix)
	}
	if len(names) > orgpolicy.MaxKeys {
		return nil, fmt.Errorf("the folder %s has %d key files; the limit is %d", orgpolicy.KeysDir, len(names), orgpolicy.MaxKeys)
	}
	keys := make([]orgpolicy.PublicKey, 0, len(names))
	for _, n := range names {
		data, err := readOrgPart(filepath.Join(kdir, n), orgpolicy.MaxKey)
		if err != nil {
			return nil, err
		}
		k, err := orgpolicy.ParsePublicKey(data)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", orgpolicy.KeysDir, clean(n), err)
		}
		// The daemon refuses two different keys with one key ID.
		if slices.ContainsFunc(keys, func(o orgpolicy.PublicKey) bool { return o.ID() == k.ID() && o.String() != k.String() }) {
			return nil, fmt.Errorf("%s has two different keys with the key ID %s", orgpolicy.KeysDir, k.ID())
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// orgKeygenResult is the JSON output of "policy org keygen". It holds no
// secret.
type orgKeygenResult struct {
	KeyID         string `json:"key_id"`
	PublicKeyFile string `json:"public_key_file"`
	SecretKeyFile string `json:"secret_key_file"`
	Encrypted     bool   `json:"encrypted"`
}

func (a *app) policyOrgKeygenCmd() *cobra.Command {
	var pubPath, secPath, passwordFile string
	var noPassword bool
	cmd := &cobra.Command{
		Use:   "keygen [--public-key FILE] [--secret-key FILE]",
		Short: "Make a key pair to sign the organisation policy",
		Long: `Keygen makes a minisign key pair to sign the organisation policy. It writes the
public key file with mode 0644 and the secret key file with mode 0600. On
Windows, only you and the system can open the secret key file. Keygen does
not write over a file.

Keygen encrypts the secret key with a password. It asks for the password
two times, with no echo, or it reads it from --password-file. The
encryption needs about 1 GiB of memory for some seconds. --no-password
writes a secret key that is not encrypted.

Put the public key file in the keys folder of the bundle. Keep the secret
key file in a safe place, for example on a computer with no network. The
minisign tool can use the same key files.`,
		Example: `  sandpit policy org keygen
  sandpit policy org keygen --secret-key ~/keys/acme.key --public-key acme.pub`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if noPassword && passwordFile != "" {
				return usagef(cmd, "give --password-file or --no-password, not both")
			}
			pubFile, err := a.absPath(pubPath)
			if err != nil {
				return err
			}
			secFile, err := a.absPath(secPath)
			if err != nil {
				return err
			}
			if pubFile == secFile {
				return usagef(cmd, "the public key file and the secret key file must be different files")
			}
			if !strings.HasSuffix(pubFile, orgpolicy.KeySuffix) {
				return usagef(cmd, "the name of the public key file must end with %s", orgpolicy.KeySuffix)
			}
			// Refuse an existing file before the slow key derivation.
			for _, f := range []string{secFile, pubFile} {
				if _, err := os.Lstat(f); err == nil {
					return &cmdError{msg: fmt.Sprintf("%s exists; keygen does not write over a file", f), hint: "Remove the file, or give another name with --public-key or --secret-key."}
				}
			}
			var password []byte
			if !noPassword {
				if password, err = a.newKeyPassword(cmd.Context(), passwordFile); err != nil {
					return err
				}
			}
			defer wipe(password)
			if len(password) > 0 {
				a.infof("Encrypting the secret key. This takes some seconds.")
			}
			pub, sec, err := orgpolicy.Keygen(string(password))
			if err != nil {
				return &cmdError{msg: err.Error()}
			}
			defer wipe(sec)
			k, err := orgpolicy.ParsePublicKey(pub)
			if err != nil {
				return &cmdError{msg: err.Error()}
			}
			if err := writeOrgKeyFiles(pubFile, secFile, pub, sec); err != nil {
				return &cmdError{msg: err.Error()}
			}
			res := orgKeygenResult{KeyID: k.ID(), PublicKeyFile: pubFile, SecretKeyFile: secFile, Encrypted: len(password) > 0}
			if a.jsonOut() {
				return a.printJSON(res)
			}
			t := newTable(a.out)
			t.row("Key ID:", res.KeyID)
			t.row("Public key:", res.PublicKeyFile)
			t.row("Secret key:", res.SecretKeyFile)
			if err := t.flush(); err != nil {
				return err
			}
			if !res.Encrypted {
				a.warnf("the secret key file is not encrypted. Keep it in a safe place.")
			}
			a.infof("Put %s in the folder %s of the bundle. Keep the secret key file secret.", filepath.Base(pubFile), orgpolicy.KeysDir)
			return nil
		},
	}
	cmd.Flags().StringVar(&pubPath, "public-key", defaultOrgPublicKey, "the public key file to write (name ends with .pub)")
	cmd.Flags().StringVar(&secPath, "secret-key", defaultOrgSecretKey, "the secret key file to write (mode 0600)")
	cmd.Flags().StringVar(&passwordFile, "password-file", "", "read the password of the secret key from this file of one line, or from a pipe")
	cmd.Flags().BoolVar(&noPassword, "no-password", false, "do not encrypt the secret key")
	return cmd
}

// newKeyPassword reads the password for a new secret key: from the file
// passwordFile, or from two prompts with no echo. The caller wipes the
// result.
func (a *app) newKeyPassword(ctx context.Context, passwordFile string) ([]byte, error) {
	if passwordFile != "" {
		return a.readPasswordFile(passwordFile)
	}
	if !a.canAsk() {
		return nil, &cmdError{
			msg:  "keygen needs a password for the secret key, and it cannot ask for one here",
			hint: "Run keygen in a terminal, or give --password-file FILE, or --no-password.",
		}
	}
	p1, err := a.readNoEcho(ctx, "Password for the secret key (no echo): ")
	if err != nil {
		return nil, &cmdError{msg: "read the password: " + err.Error()}
	}
	p1 = bytes.TrimRight(p1, "\r\n")
	if len(p1) == 0 {
		return nil, &cmdError{msg: "the password is empty", hint: "Give a password, or use --no-password."}
	}
	p2, err := a.readNoEcho(ctx, "Type the password again (no echo): ")
	if err != nil {
		wipe(p1)
		return nil, &cmdError{msg: "read the password: " + err.Error()}
	}
	same := bytes.Equal(p1, bytes.TrimRight(p2, "\r\n"))
	wipe(p2)
	if !same {
		wipe(p1)
		return nil, &cmdError{msg: "the two passwords are not the same"}
	}
	return p1, nil
}

// readPasswordFile reads a password from a file of one line: the content
// with the line end removed. The file can be a pipe, for example
// --password-file <(command) of a shell. The errors name the file, never
// the content.
func (a *app) readPasswordFile(p string) ([]byte, error) {
	file, err := a.absPath(p)
	if err != nil {
		return nil, err
	}
	b, err := readOrgFile(file, maxPasswordFile, true)
	if err != nil {
		var pe *orgPartError
		if errors.As(err, &pe) {
			return nil, &cmdError{msg: fmt.Sprintf("read the password file %s: %s", file, pathErrText(pe.err))}
		}
		return nil, &cmdError{msg: fmt.Sprintf("the password file %s is not a regular file or a pipe of at most %d bytes", file, maxPasswordFile)}
	}
	v := bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
	if len(v) == 0 {
		wipe(b)
		return nil, &cmdError{msg: fmt.Sprintf("the password file %s is empty", file)}
	}
	if bytes.ContainsAny(v, "\r\n") {
		wipe(b)
		return nil, &cmdError{msg: fmt.Sprintf("the password file %s has more than one line", file)}
	}
	return v, nil
}

// orgSignResult is the JSON output of "policy org sign". It holds no
// secret.
type orgSignResult struct {
	Name          string    `json:"name"`
	Serial        int64     `json:"serial"`
	Expires       time.Time `json:"expires"`
	KeyID         string    `json:"key_id"`
	SignatureFile string    `json:"signature_file"`
}

func (a *app) policyOrgSignCmd() *cobra.Command {
	var secPath, passwordFile, output string
	cmd := &cobra.Command{
		Use:   "sign POLICY [--secret-key FILE] [--output FILE]",
		Short: "Sign an organisation policy document",
		Long: `Sign checks the policy document POLICY and signs it with the secret key of
keygen or of the minisign tool. It writes the signature to POLICY.minisig,
or to --output. It writes over an old signature.

For an encrypted secret key, sign asks for the password with no echo, or it
reads it from --password-file. Sign never prints the key or the password.

In the bundle folder, the document is org-policy.yaml and the signature is
org-policy.yaml.minisig. Replace the document first and the signature last.`,
		Example: `  sandpit policy org sign org-policy.yaml --secret-key ~/keys/acme.key
  sandpit policy org sign org-policy.yaml --password-file /run/secrets/org-key-password`,
		Args: exactArgs(1, "one policy file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			docFile, err := a.absPath(args[0])
			if err != nil {
				return err
			}
			secFile, err := a.absPath(secPath)
			if err != nil {
				return err
			}
			outFile := docFile + ".minisig"
			if output != "" {
				if outFile, err = a.absPath(output); err != nil {
					return err
				}
			}
			if outFile == docFile || outFile == secFile {
				return usagef(cmd, "the signature file must not be the policy file or the secret key file")
			}
			doc, err := readOrgPart(docFile, orgpolicy.MaxDocument)
			if err != nil {
				return &cmdError{msg: "the policy file: " + err.Error()}
			}
			d, err := orgpolicy.ParseDocument(doc)
			if err != nil {
				return &cmdError{msg: fmt.Sprintf("%s is not a valid organisation policy: %s", docFile, oneLine(err.Error()))}
			}
			sec, err := a.readSecretKeyFile(secFile)
			if err != nil {
				return err
			}
			defer wipe(sec)
			var password []byte
			if minisign.IsEncrypted(sec) {
				if password, err = a.keyPassword(cmd.Context(), passwordFile, secFile); err != nil {
					return err
				}
			} else if passwordFile != "" {
				a.warnf("the secret key is not encrypted, so sign does not use --password-file.")
			}
			defer wipe(password)
			sig, err := orgpolicy.Sign(sec, string(password), doc)
			if err != nil {
				return &cmdError{msg: "sign the policy: " + oneLine(err.Error())}
			}
			kid, err := orgpolicy.SignatureKeyID(sig)
			if err != nil {
				return &cmdError{msg: err.Error()}
			}
			if err := writeFileAtomic(outFile, sig, 0o644); err != nil {
				return &cmdError{msg: fmt.Sprintf("write the signature file %s: %s", outFile, pathErrText(err))}
			}
			m := d.Metadata
			res := orgSignResult{Name: m.Name, Serial: m.Serial, Expires: m.Expires.UTC(), KeyID: kid, SignatureFile: outFile}
			if a.jsonOut() {
				if err := a.printJSON(res); err != nil {
					return err
				}
			} else {
				t := newTable(a.out)
				t.row("Name:", res.Name)
				t.row("Serial:", strconv.FormatInt(res.Serial, 10))
				t.row("Expires:", res.Expires.Format(time.RFC3339))
				t.row("Key ID:", res.KeyID)
				t.row("Signature:", res.SignatureFile)
				if err := t.flush(); err != nil {
					return err
				}
			}
			now := time.Now()
			switch {
			case now.After(m.Expires):
				a.warnf("the policy expired on %s. The daemon refuses it.", m.Expires.UTC().Format(time.RFC3339))
			case m.Expires.Sub(now) < orgpolicy.ExpiryWarning:
				a.warnf("the policy expires on %s, in less than 7 days.", m.Expires.UTC().Format(time.RFC3339))
			}
			if m.Issued.After(now.Add(orgpolicy.ClockSkew)) {
				a.warnf("the policy is issued at %s, which is in the future. The daemon refuses it until then.", m.Issued.UTC().Format(time.RFC3339))
			}
			if filepath.Base(docFile) != orgpolicy.PolicyFile || filepath.Base(outFile) != orgpolicy.SignatureFile {
				a.infof("In the bundle folder, name the files %s and %s.", orgpolicy.PolicyFile, orgpolicy.SignatureFile)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&secPath, "secret-key", defaultOrgSecretKey, "the secret key file")
	cmd.Flags().StringVar(&passwordFile, "password-file", "", "read the password of the secret key from this file of one line, or from a pipe")
	cmd.Flags().StringVarP(&output, "output", "o", "", "the signature file to write (default: POLICY.minisig)")
	return cmd
}

// readSecretKeyFile reads a secret key file, at most
// orgpolicy.MaxSecretKey bytes. On Unix, it warns when other users can
// read the file. The errors never hold the content.
func (a *app) readSecretKeyFile(file string) ([]byte, error) {
	sec, err := readOrgPart(file, orgpolicy.MaxSecretKey)
	if err != nil {
		var pe *orgPartError
		if errors.As(err, &pe) {
			return nil, &cmdError{msg: fmt.Sprintf("read the secret key file %s: %s", file, pathErrText(pe.err)), hint: "Give the secret key file of keygen with --secret-key FILE."}
		}
		return nil, &cmdError{msg: fmt.Sprintf("the secret key file %s is not a regular file of at most %d bytes", file, orgpolicy.MaxSecretKey)}
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(file); err == nil && fi.Mode().Perm()&0o077 != 0 {
			a.warnf("other users can read the secret key file %s. Run: chmod 600 %s", file, file)
		}
	}
	return sec, nil
}

// keyPassword reads the password of an encrypted secret key: from the file
// passwordFile, or from a prompt with no echo. The caller wipes the result.
func (a *app) keyPassword(ctx context.Context, passwordFile, secFile string) ([]byte, error) {
	if passwordFile != "" {
		return a.readPasswordFile(passwordFile)
	}
	if !a.canAsk() {
		return nil, &cmdError{
			msg:  "the secret key is encrypted, and sign cannot ask for its password here",
			hint: "Run sign in a terminal, or give --password-file FILE.",
		}
	}
	p, err := a.readNoEcho(ctx, fmt.Sprintf("Password for %s (no echo): ", filepath.Base(secFile)))
	if err != nil {
		return nil, &cmdError{msg: "read the password: " + err.Error()}
	}
	p = bytes.TrimRight(p, "\r\n")
	if len(p) == 0 {
		return nil, &cmdError{msg: "the password is empty"}
	}
	return p, nil
}

// writeFileAtomic writes data to a new file in the folder of path, and
// renames it to path. A reader never sees half a file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
