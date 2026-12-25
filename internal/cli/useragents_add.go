package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agentdef/agentapi"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The sources of sandpit agent add: a file, a URL, the standard input, and
// kits.

const (
	// agentFetchTimeout limits the download of an agent file.
	agentFetchTimeout = 30 * time.Second
	// maxAgentRedirects limits the redirects of the download.
	maxAgentRedirects = 5
	// maxShownErrors limits the errors of an agent file on the screen.
	maxShownErrors = 20
)

// agentSourceFile is an agent file that is not in the daemon yet.
type agentSourceFile struct {
	// name is the name of the source for messages, and the start of each
	// error of the file.
	name string
	text string
	// origin goes into the stored file. It is empty for a file of this
	// computer.
	origin string
	// foreign tells that the user must confirm the values of the file.
	foreign bool
	// digest is "sha256:" and the SHA-256 of the file.
	digest string
	def    *agentdef.Definition
}

func (a *app) agentAddCmd() *cobra.Command {
	var (
		name, digest string
		replace, yes bool
	)
	cmd := &cobra.Command{
		Use:   "add FILE|URL|KIT... [--replace] [--yes [--digest DIGEST]]",
		Short: "Add an agent of your own",
		Long: `Add gives the daemon an agent file, so that sandpit run NAME starts the
agent. Give one of these sources:

  - FILE: an agent file on this computer, or - for the standard input
  - URL: the https:// address of an agent file
  - KIT: the reference of a workload kit, and then the other kits. Add makes
    an agent file from them. Give the arguments of a kit after its
    reference, for example ghcr.io/acme/kit:1,region=eu.

Add checks the file and shows the line of each error. It then shows what
the agent gets: its commands, its credentials and its hosts. It asks before
it keeps a file from the internet, from the standard input, or from kits.
For kits, add also stores a grant for their permissions, so that a new
sandbox needs no kit approval.

With no terminal, add cannot ask. It shows a file from the internet with its
digest, and stops. When the values are correct, run the command again with
--yes and --digest. Add then refuses a file that changed after the check.

` + agentFileDocs + `
Do not write a password or an API key in the file. Set a key with
sandpit secret set.`,
		Example: `  sandpit agent add ./my-agent.yaml
  sandpit agent add https://example.com/my-agent.yaml
  sandpit agent add ghcr.io/acme/agent-kit:1 --name acme`,
		Args: minArgs(1, "a FILE, a URL or one or more KITs"),
		RunE: func(cmd *cobra.Command, args []string) error {
			kits := a.isKitSource(args[0])
			switch {
			case !kits && len(args) > 1:
				return usagef(cmd, "give one FILE or URL, or only kits")
			case !kits && name != "":
				return usagef(cmd, "--name works only with a kit. For a file, change the key name in the file")
			case kits && digest != "":
				return usagef(cmd, "--digest works only with a FILE or a URL. For a kit, give the digest in the reference: NAME@sha256:...")
			case digest != "" && !fileDigest.MatchString(digest):
				return usagef(cmd, "bad --digest: give sha256: and 64 lower-case hexadecimal digits")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			// First, so that an older daemon refuses the command before the
			// user answers a question or a kit builds.
			have, err := c.ListAgents(ctx, false)
			if err != nil {
				return a.noAgentsErr(err)
			}
			if kits {
				return a.addKitAgent(cmd, ctx, c, args, name, have, replace, yes)
			}
			src, err := a.readAgentSource(cmd, ctx, args[0])
			if err != nil {
				return err
			}
			if digest != "" && digest != src.digest {
				return &cmdError{msg: "the agent file is not the file that you checked: its digest is " + src.digest,
					hint: "Run the command again without --yes and --digest, and check the values."}
			}
			if err := checkReplace(have, src.def.Name, replace); err != nil {
				return err
			}
			if err := a.confirmAgent(src, have, yes); err != nil {
				return err
			}
			return a.sendAgent(ctx, c, src, replace)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&name, "name", "", "name of the agent, for a kit (default: from the reference of the first kit)")
	fs.BoolVar(&replace, "replace", false, "replace the agent file with the same name")
	fs.BoolVarP(&yes, "yes", "y", false, "do not ask for a confirmation")
	fs.StringVar(&digest, "digest", "", "accept only a file with this digest, for example sha256:0123..., as add shows it")
	return cmd
}

// fileDigest matches the digest of an agent file.
var fileDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// isKitSource tells if the first source of agent add is a kit: an OCI layout,
// a folder, or a registry reference. A name of a file wins over a reference.
func (a *app) isKitSource(s string) bool {
	if s == "-" || strings.Contains(s, "://") {
		return false
	}
	if strings.HasPrefix(s, kitLayoutPrefix) {
		return true
	}
	ref, _, _ := strings.Cut(s, ",")
	for _, p := range []string{s, ref} {
		if abs, err := a.absPath(p); err == nil {
			if fi, err := a.probes.stat(abs); err == nil {
				return fi.IsDir()
			}
		}
	}
	if isFolderKit(ref) || slices.Contains([]string{".yaml", ".yml", ".json"}, strings.ToLower(path.Ext(ref))) {
		return false
	}
	// A word with no "/", ":" or "@" is a file name with an error, and not
	// a kit of the Docker Hub library.
	return strings.ContainsAny(ref, "/:@")
}

// readAgentSource reads and checks an agent file from a path, a URL or the
// standard input.
func (a *app) readAgentSource(cmd *cobra.Command, ctx context.Context, source string) (*agentSourceFile, error) {
	src := &agentSourceFile{name: source}
	var data []byte
	var err error
	switch {
	case source == "-":
		src.name, src.foreign = "stdin", true
		data, err = io.ReadAll(io.LimitReader(a.stdin, agentdef.MaxFileSize+1))
		if err != nil {
			return nil, &cmdError{msg: "cannot read the agent file from the standard input: " + err.Error()}
		}
	case strings.Contains(source, "://"):
		u, err := agentURL(source)
		if err != nil {
			return nil, usagef(cmd, "%s", err.Error())
		}
		src.foreign = true
		// A query can hold a token.
		shown := *u
		shown.RawQuery, shown.Fragment = "", ""
		src.origin = shown.String()
		if src.name = path.Base(shown.Path); src.name == "/" || src.name == "." {
			src.name = shown.Host
		}
		if data, err = a.fetchAgentFile(ctx, u); err != nil {
			return nil, err
		}
	default:
		p, err := a.absPath(source)
		if err != nil {
			return nil, err
		}
		if data, err = agentdef.ReadFile(p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, &cmdError{msg: "no such file: " + source, hint: "Give the path or the https:// address of an agent file, or the reference of a kit, for example ghcr.io/acme/agent-kit:1."}
			}
			return nil, &cmdError{msg: "cannot read the agent file: " + err.Error()}
		}
	}
	src.text = string(data)
	src.digest = fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	if src.def, err = agentdef.Parse(src.name, data); err != nil {
		return nil, agentFileErr(src.name, err)
	}
	if refs := src.def.HostRefs(); src.foreign && len(refs) > 0 {
		// The daemon reads these paths, and gives the content to the
		// sandbox of the agent.
		return nil, &cmdError{msg: "the agent file uses an image from a path of this computer, and the file is not from this computer: " + oneLine(strings.Join(refs, ", ")),
			hint: "If you trust the file, save it on this computer, and run: sandpit agent add FILE"}
	}
	return src, nil
}

// agentFileErr is the error of an agent file, with one line for each error of
// the file.
func agentFileErr(name string, err error) error {
	list := agentdef.Errors(err)
	if len(list) == 0 {
		return &cmdError{msg: err.Error()}
	}
	msg := "the agent file " + oneLine(name) + " is not valid:"
	for _, e := range list[:min(len(list), maxShownErrors)] {
		msg += "\n  " + e.Error()
	}
	if n := len(list) - maxShownErrors; n > 0 {
		msg += fmt.Sprintf("\n  and %s", plural(n, "more error"))
	}
	return &cmdError{msg: msg, hint: agentFileDocs}
}

// agentURL checks the URL of an agent file.
func agentURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Host == "":
		return nil, errors.New("the URL of the agent file is not valid")
	case u.Scheme != "https":
		return nil, errors.New("the URL of an agent file must start with https://. For another source, download the file first and check it")
	case u.User != nil:
		return nil, errors.New("the URL of an agent file must not have a user name or a password. Download the file first")
	}
	return u, nil
}

// githubBlob matches the path of the page of a file on github.com.
var githubBlob = regexp.MustCompile(`^/([^/]+/[^/]+)/blob/(.+)$`)

// webPageHint tells how to get the file that a web page shows.
func webPageHint(u *url.URL) string {
	if m := githubBlob.FindStringSubmatch(u.Path); m != nil && u.Host == "github.com" {
		return "Use the address of the file: https://raw.githubusercontent.com/" + oneLine(m[1]+"/"+m[2])
	}
	return "Use the address of the file, for example the address of the Raw button."
}

// fetchAgentFile downloads an agent file. It uses the proxy of the
// environment, and it follows redirects only to https addresses.
func (a *app) fetchAgentFile(ctx context.Context, u *url.URL) ([]byte, error) {
	hc := &http.Client{
		Timeout:   agentFetchTimeout,
		Transport: a.d.HTTPTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			switch {
			case len(via) > maxAgentRedirects:
				return fmt.Errorf("more than %d redirects", maxAgentRedirects)
			case req.URL.Scheme != "https":
				return errors.New("a redirect to an address that is not https")
			}
			return nil
		},
	}
	fail := func(format string, args ...any) error {
		return &cmdError{msg: "cannot download the agent file from " + u.Host + ": " + fmt.Sprintf(format, args...)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fail("the address is not valid")
	}
	req.Header.Set("User-Agent", "sandpit-cli/"+version.Version)
	req.Header.Set("Accept", "application/yaml, text/yaml, text/plain, */*")
	resp, err := hc.Do(req)
	if err != nil {
		// The error of the client has the URL, and its query can hold a
		// token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fail("%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fail("the server answered with HTTP status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, agentdef.MaxFileSize+1))
	if err != nil {
		return nil, fail("%v", err)
	}
	ct, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	if strings.EqualFold(strings.TrimSpace(ct), "text/html") || strings.HasPrefix(strings.TrimSpace(string(data[:min(len(data), 512)])), "<") {
		return nil, &cmdError{msg: "the address gives a web page, and not an agent file", hint: webPageHint(u)}
	}
	return data, nil
}

// checkReplace refuses an agent that has an agent file, unless the user gave
// --replace.
func checkReplace(have []api.AgentInfo, name string, replace bool) error {
	for _, ag := range have {
		if ag.Name == name && ag.Source == api.AgentSourceUser && !replace {
			return &cmdError{msg: "the agent " + name + " has an agent file",
				hint: "To replace the file, add --replace. To see it, run: sandpit agent show " + name + " --yaml"}
		}
	}
	return nil
}

// confirmAgent shows what the agent gets, and asks the user when the file is
// not from this computer.
func (a *app) confirmAgent(src *agentSourceFile, have []api.AgentInfo, yes bool) error {
	info := api.AgentInfo{Name: src.def.Name, Source: api.AgentSourceUser}
	agentapi.Fill(&info, src.def.Adapter(nil), src.def)
	builtin := slices.ContainsFunc(have, func(ag api.AgentInfo) bool {
		return ag.Name == info.Name && (ag.Source == api.AgentSourceBuiltin || ag.Overrides != nil && *ag.Overrides)
	})
	if src.foreign || !a.quiet {
		if info.Template = nil; src.def.Image != "" {
			info.Template = &src.def.Image
		}
		if err := printAgentFile(a.errOut, src, info); err != nil {
			return err
		}
		if builtin {
			fmt.Fprintf(a.errOut, "The file changes the built-in agent %s for each new sandbox.\n", info.Name)
		}
	}
	if !src.foreign || yes {
		return nil
	}
	return a.askAgent("the agent file is not from this computer, and it needs a confirmation", "Add this agent?", " --digest "+src.digest, src.name == "stdin")
}

// askAgent asks the user to accept what the command showed. The standard
// input gives no answer when it is the agent file. options are the options
// after --yes that accept the same values in another run.
func (a *app) askAgent(why, question, options string, stdinUsed bool) error {
	if stdinUsed || !a.canAsk() {
		return &cmdError{msg: why, hint: "Check the values above, then run the command again with --yes" + options + "."}
	}
	return a.confirm(question, "")
}

// printAgentFile shows an agent file that is not in the daemon.
func printAgentFile(w io.Writer, src *agentSourceFile, info api.AgentInfo) error {
	from := src.origin
	if from == "" {
		from = src.name
	}
	info.File = &from
	if err := printAgent(w, info); err != nil {
		return err
	}
	if src.foreign {
		printAgentDetails(w, src.def)
		fmt.Fprintf(w, "Digest of the file: %s\n", src.digest)
	}
	if len(strs(info.Services)) > 0 {
		fmt.Fprintln(w, "A sandbox of the agent can use these credentials at the hosts of each service. The keys stay on the host.")
	}
	return nil
}

// printAgentDetails shows the values of an agent file that printAgent does
// not have, for a file that the user did not write. The content of a file in
// the home folder can hold a command, for example a hook of the agent, and a
// variable can load a library. As in printAgent, no value is cut.
func printAgentDetails(w io.Writer, def *agentdef.Definition) {
	table := func(m map[string]string) {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			fmt.Fprintf(w, "  %s=%s\n", oneLine(k), oneLine(m[k]))
		}
	}
	for _, k := range def.Kits {
		if len(k.Args) > 0 {
			fmt.Fprintf(w, "Arguments of the kit %s:\n", oneLine(k.Ref))
			table(k.Args)
		}
	}
	if m := def.Model; m != nil {
		fmt.Fprintf(w, "Environment with a model server (%s):\n", oneLine(m.API))
		table(m.Env)
	}
	if m := def.MCP; m != nil {
		fmt.Fprintf(w, "MCP servers: in %s, key %s, URL key %s", oneLine(m.Path), oneLine(m.Key), oneLine(m.URLKey))
		if m.Type != "" {
			fmt.Fprintf(w, ", type %s", oneLine(m.Type))
		}
		fmt.Fprintln(w)
	}
	if len(def.State) > 0 {
		fmt.Fprintf(w, "Not in a saved template: %s\n", oneLine(strings.Join(def.State, ", ")))
	}
	files := slices.Clone(def.Files)
	if def.WorkspaceTrust != nil {
		files = append(files, *def.WorkspaceTrust)
	}
	for _, f := range files {
		when := "written when it does not exist"
		if f.Overwrite {
			when = "written at each start"
		}
		if f.Mode != 0 {
			when += fmt.Sprintf(", mode %04o", f.Mode)
		}
		fmt.Fprintf(w, "Content of %s (%s):\n", oneLine(f.Path), when)
		for _, l := range strings.Split(strings.TrimSuffix(f.Text, "\n"), "\n") {
			fmt.Fprintf(w, "  %s\n", oneLine(l))
		}
	}
}

// sendAgent sends an agent file to the daemon and tells what to do next.
func (a *app) sendAgent(ctx context.Context, c *client.Client, src *agentSourceFile, replace bool) error {
	add := api.AgentAdd{Definition: src.text}
	if src.origin != "" {
		add.Origin = &src.origin
	}
	if replace {
		add.Replace = &replace
	}
	ag, err := c.AddAgent(ctx, add)
	if err != nil {
		return err
	}
	return a.printAdded(ctx, c, ag)
}

// printAdded prints the result of agent add.
func (a *app) printAdded(ctx context.Context, c *client.Client, ag *api.AgentInfo) error {
	switch {
	case a.jsonOut():
		return a.printJSON(ag)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, oneLine(ag.Name))
		return err
	}
	if _, err := fmt.Fprintf(a.out, "Added the agent %s.\n", oneLine(ag.Name)); err != nil {
		return err
	}
	if s := strs(ag.Services); len(s) > 0 && !a.hasCredential(ctx, c, s) {
		a.infof("No credential for %s is set. To set one, run: sandpit secret set %s", oneLine(strings.Join(s, ", ")), oneLine(s[0]))
	}
	if ag.Build != nil && !ag.TemplateReady {
		a.infof("The first sandbox of the agent makes its template. This can take some minutes.")
	}
	a.infof("To start the agent, go to the folder of a project and run: sandpit run %s", oneLine(ag.Name))
	return nil
}

// hasCredential tells if the daemon has a credential of one of the
// services. At an error, it tells yes, because the line is only a help.
func (a *app) hasCredential(ctx context.Context, c *client.Client, services []string) bool {
	list, err := c.ListSecrets(ctx)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(list, func(s api.Secret) bool { return s.Scope == "global" && slices.Contains(services, s.Name) })
}

// addKitAgent adds an agent that kits make: it inspects the kits, asks for
// their permissions, and stores an agent file and a grant.
func (a *app) addKitAgent(cmd *cobra.Command, ctx context.Context, c *client.Client, args []string, name string, have []api.AgentInfo, replace, yes bool) error {
	if name != "" && !agentdef.ValidName(name) {
		return usagef(cmd, "bad --name %q: use 1 to %d lower-case letters, digits and single hyphens, and start with a letter", name, agentdef.MaxName)
	}
	refs, err := a.kitRefs(cmd, args, "kit")
	if err != nil {
		return err
	}
	if name == "" {
		if name = agentdef.KitName(refs[0].Ref); name == "" {
			return usagef(cmd, "the reference of the kit gives no name for the agent. Give one with --name")
		}
	}
	var list []agentdef.Kit
	for _, k := range refs {
		kit := agentdef.Kit{Ref: k.Ref}
		if k.Args != nil {
			kit.Args = *k.Args
		}
		list = append(list, kit)
	}
	for _, ag := range have {
		if ag.Name == name && (ag.Source == api.AgentSourceBuiltin || ag.Overrides != nil && *ag.Overrides) {
			return &cmdError{msg: name + " is a built-in agent, and kits cannot change it", hint: "Give the agent another name with --name."}
		}
	}
	if err := checkReplace(have, name, replace); err != nil {
		return err
	}
	ins, err := a.inspectOrPull(ctx, c, api.KitInspectRequest{Kits: refs})
	if err != nil {
		return err
	}
	if len(ins.Kits) == 0 || ins.Kits[0].Kind != api.KitKindWorkload {
		return &cmdError{msg: "the first kit is not a workload kit, so it has no agent", hint: "Give the workload kit first, and then the mixin kits."}
	}
	text, err := agentdef.KitFile(name, kitCell(str(ins.Kits[0].DisplayName)), list)
	if err != nil {
		return agentFileErr(name+agentdef.Extension, err)
	}
	fmt.Fprintf(a.errOut, "Agent: %s\n", name)
	printKitInspection(a.errOut, ins)
	if u := deref(ins.Unsupported); len(u) > 0 {
		return &cmdError{msg: "this daemon does not support capability types that the kits need: " + kitLine(strings.Join(u, ", ")),
			hint: "A create with these kits fails. Use other kits."}
	}
	if !yes {
		if err := a.askAgent("the kits need a confirmation", "Add this agent, and store a grant for these permissions?", "", false); err != nil {
			return err
		}
	}
	add := api.AgentAdd{Definition: text}
	if replace {
		add.Replace = &replace
	}
	ag, err := c.AddAgent(ctx, add)
	if err != nil {
		return err
	}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs, Accept: ptr(acceptTypes(ins))}); err != nil {
		a.warnf("the daemon has the agent %s, but not a grant for its kits: %s. The first sandbox asks for the permissions.", name, oneLine(apiMessage(err)))
	}
	return a.printAdded(ctx, c, ag)
}

// inspectOrPull inspects kits. It pulls the kits that the host does not have.
func (a *app) inspectOrPull(ctx context.Context, c *client.Client, req api.KitInspectRequest) (*api.KitInspection, error) {
	ins, err := c.InspectKit(ctx, req)
	if !client.IsNotFound(err) {
		return ins, err
	}
	for _, k := range req.Kits {
		if a.findKit(ctx, c, k.Ref) != nil {
			continue
		}
		a.infof("Pulling %s...", clean(k.Ref))
		op, err := c.PullKit(ctx, k.Ref)
		if err != nil {
			return nil, err
		}
		if _, err = a.waitOp(ctx, c, op.Id, "pull"); err != nil {
			return nil, err
		}
	}
	return c.InspectKit(ctx, req)
}
