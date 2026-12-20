package sandbox

import (
	"errors"
	"path"
	"regexp"
	"strings"

	"github.com/itbm/sandpit/internal/credentials"
	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/kits"
	"github.com/itbm/sandpit/internal/oauth"
)

// The oauth form of credential@1 (see kitCredentialHandler).
//
// A kit credential with the oauth form uses the tokens of a login. The
// secret store keeps them as an OAuth record under the service of the
// credential. The guest never gets a real token:
//
//   - The proxy owns the token endpoint of the kit. A login of the guest
//     goes through the proxy. The proxy keeps the tokens in the sandbox
//     scope of the secret store and gives the guest the sentinels of the
//     kit. A refresh of the guest gets the sentinels again, and the proxy
//     refreshes the real tokens on the host (oauth.Proxy.KitRoundTrip).
//   - The proxy puts the real access token into the requests to the
//     resource hosts of the kit, in the place of the access sentinel
//     (credentials.ServiceFromKit).
//   - A start with a record writes the credential file of the kit with
//     the sentinels (kitCredFiles), before the startup hooks.
//
// An optional credential with a token endpoint and no value stays wired,
// so that the proxy owns the first login of the guest. It gets no guest
// variable and no credential file. A credential with an OAuth record gets
// no guest variable either: the variable of the apiKey form would make
// the agent use an API key in the place of the login.
//
// Sandpit refuses oauth passthrough (credentials.ErrKitOAuth), because the
// real tokens would go into the sandbox.

// kitCredValue tells what the secret store has for one kit credential.
type kitCredValue struct {
	// text is a value for the apiKey form. rec is an OAuth record for the
	// oauth form.
	text, rec bool
}

// has tells if the credential has a value that the proxy can use.
func (v kitCredValue) has() bool { return v.text || v.rec }

// kitWired is a credential of a start that the proxy applies, with what
// the secret store has for it. An optional credential that a login in the
// sandbox can give a value has no value yet.
type kitWired struct {
	c kitCred
	v kitCredValue
}

// kitCredValueOf tells what the secret store has for the kit credential c
// of the sandbox name. A text value counts only for a credential with the
// apiKey form, and an OAuth record only for one with the oauth form, as
// the proxy applies them (credentials.Injector). The error is an error of
// the store.
func (m *manager) kitCredValueOf(name string, c kitCred) (kitCredValue, error) {
	var v kitCredValue
	if m.sec == nil {
		return v, nil
	}
	var err error
	if c.b.Credential.APIKey != nil {
		if v.text, err = credentials.HasKitValue(m.sec, name, c.b.Service); err != nil {
			return kitCredValue{}, err
		}
	}
	if c.b.Credential.OAuth != nil {
		if v.rec, err = credentials.HasKitOAuth(m.sec, name, c.b.Service); err != nil {
			return kitCredValue{}, err
		}
	}
	return v, nil
}

// kitCredLogin tells if a login in the sandbox can give the kit
// credential c a value: c has the oauth form with a token endpoint.
func kitCredLogin(c kitCred) bool {
	o := c.b.Credential.OAuth
	return o != nil && o.TokenEndpoint != nil && o.TokenEndpoint.Host != ""
}

// kitCredLoginCommand returns the command that logs in on the host for a
// kit credential with the oauth form whose service has a built-in OAuth
// provider, or "".
func kitCredLoginCommand(c kitCred) string {
	if c.b.Credential.OAuth == nil {
		return ""
	}
	if _, ok := oauth.ProviderList(oauth.Providers()).ForService(c.b.Service); !ok {
		return ""
	}
	return "sandpit secret login " + c.b.Service
}

// kitCredOAuthHelp returns the sentences that tell how to give the kit
// credential c of the sandbox name a value, for a credential with the
// oauth form. start is true for a text of the start, false for a text of
// the create. private are the argument values of the kits (see
// kitCredSetCommand).
func kitCredOAuthHelp(c kitCred, name string, private []string, start bool) string {
	var out []string
	if !c.b.Required && kitCredLogin(c) {
		out = append(out, "To use it, log in from the sandbox. The proxy keeps the tokens on the host, and the sandbox gets only placeholders.")
	}
	if cmd := kitCredLoginCommand(c); cmd != "" {
		when := "before the start"
		if start {
			when = "then start the sandbox again"
		}
		out = append(out, "To log in on the host "+when+", run: "+cmd)
	}
	if c.b.Credential.APIKey != nil {
		when := "before the start"
		if start {
			when = "then start the sandbox again"
		}
		out = append(out, "To use an API key, set it "+when+": "+kitCredSetCommand(c, name, private))
	}
	if len(out) == 0 && c.b.Required {
		if kitCredLogin(c) {
			out = append(out, "Sandpit gets it only from a login in the sandbox, so use kits that make it optional.")
		} else {
			out = append(out, "Sandpit cannot get a value for it, so use kits that make it optional.")
		}
	}
	return strings.Join(out, " ")
}

// kitCredFiles makes the credential files of the wired runtime credentials
// that have an OAuth record (credentials.KitCredentialFile). Each file has
// the sentinels of the kit, never a real token, and replaces the file
// that exists in the guest. A file that Sandpit cannot make gives a
// warning, and the kits start without it. An error of the secret store
// stops the start. No text holds the path or the content of a file.
func (m *manager) kitCredFiles(kr *kitRun, wired []kitWired) ([]guestproto.KitFile, []string, error) {
	name := kr.sb.Name
	var files []guestproto.KitFile
	var warnings []string
	home, homeKnown := "", false
	for _, w := range wired {
		o := w.c.b.Credential.OAuth
		if !w.v.rec || w.c.b.Phase != kits.PhaseRuntime || o == nil || o.CredentialFile == nil {
			continue
		}
		p := o.CredentialFile.Path
		if rel, ok := strings.CutPrefix(p, "~/"); ok {
			if !homeKnown {
				home, homeKnown = m.kitCredHome(kr), true
			}
			if home == "" {
				warnings = append(warnings, kitCredWarning+w.c.b.Service+" has a credential file in the home folder of the image user. The image gives this user as a number, so Sandpit cannot find the home folder. The kits start without the file.")
				continue
			}
			p = path.Join(home, rel)
		}
		content, ok, err := credentials.KitCredentialFile(m.sec, name, w.c.def, o.CredentialFile)
		switch {
		case errors.Is(err, credentials.ErrKitCredentialFile):
			warnings = append(warnings, kitCredWarning+w.c.b.Service+" has an OAuth record that Sandpit cannot write as the credential file of the kit. The kits start without the file. To make a new record, log in again from the sandbox.")
			continue
		case err != nil:
			return nil, nil, kitCredStoreError(name, w.c.b.Service)
		case !ok:
			continue
		}
		files = kitPutFile(files, guestproto.KitFile{Path: p, Content: content, Mode: 0o600, Overwrite: true})
	}
	return files, warnings, nil
}

// kitImageUserName is a user name that the guest agent can find in
// /etc/passwd. It never is a number.
var kitImageUserName = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

// kitCredHome returns the home folder of the user that the guest agent
// writes the kit files for, or "" when the daemon cannot tell it:
//
//   - With no sbx@1 user, the agent user (agentIdentity).
//   - The image user root, or no user: /root.
//   - Another image user with a name: /home/NAME, the home folder of a
//     user that useradd makes.
//   - An image user that is a number: "".
func (m *manager) kitCredHome(kr *kitRun) string {
	cfg := &kr.tr.Config
	if !cfg.ImageUser {
		_, home, _, _ := m.agentIdentity(kr.sb)
		return home
	}
	u, _, _ := strings.Cut(cfg.User, ":")
	switch {
	case u == "" || u == "root" || u == "0":
		return "/root"
	case kitImageUserName.MatchString(u):
		return "/home/" + u
	}
	return ""
}

// kitPutFile adds f to files, in the place of a file with the same path.
func kitPutFile(files []guestproto.KitFile, f guestproto.KitFile) []guestproto.KitFile {
	for i := range files {
		if files[i].Path == f.Path {
			files[i] = f
			return files
		}
	}
	return append(files, f)
}
