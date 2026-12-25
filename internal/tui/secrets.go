package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func init() { registerTab(4, newSecretsTab) }

// Limits of the text of a secret form, as in the CLI and the secret store
// of the daemon.
const (
	// maxSecretName is the largest number of bytes of a secret name.
	maxSecretName = 128
	// maxScopeName is the largest number of bytes of a scope: "global",
	// the name of a sandbox, or the scope of an account.
	maxScopeName = 128
	// maxSecretValue is the largest number of bytes of a secret value.
	maxSecretValue = 64 << 10
)

// scopeGlobal is the scope of a secret for all sandboxes.
const scopeGlobal = "global"

// Messages of the Secrets tab.
type (
	// secretsMsg is the result of a list of the secrets.
	secretsMsg struct {
		t    *secretsTab
		list []api.Secret
		err  error
	}
	// secretDoneMsg is the result of a set or a remove of a secret.
	secretDoneMsg struct {
		t    *secretsTab
		done string
		what string
		err  error
	}
)

// navKeys are the keys that move the selection in a list.
type navKeys struct {
	up, down, pageUp, pageDown, home, end key.Binding
}

func newNavKeys() navKeys {
	return navKeys{
		up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		pageUp:   key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "page up")),
		pageDown: key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "page down")),
		home:     key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		end:      key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
	}
}

func (n navKeys) all() []key.Binding {
	return []key.Binding{n.up, n.down, n.pageUp, n.pageDown, n.home, n.end}
}

// listNav is the selection in a list of rows that have a key, for the
// Secrets and the Templates tabs. cursor is the key of the selected row,
// and pos is its index. When the row goes away, the row at the same index
// becomes the selected row. offset is the index of the first row on the
// screen.
type listNav struct {
	cursor string
	pos    int
	offset int
}

// index returns the index of the selected row. keys must not be empty.
func (n *listNav) index(keys []string) int {
	for i, k := range keys {
		if k == n.cursor {
			return i
		}
	}
	return min(max(n.pos, 0), len(keys)-1)
}

// fix keeps the selection on a row that exists, and on a screen of h
// rows.
func (n *listNav) fix(keys []string, h int) {
	if len(keys) == 0 {
		n.offset = 0
		return
	}
	i := n.index(keys)
	n.cursor, n.pos = keys[i], i
	h = max(h, 1)
	if i < n.offset {
		n.offset = i
	}
	if i >= n.offset+h {
		n.offset = i - h + 1
	}
	n.offset = max(min(n.offset, len(keys)-h), 0)
}

// key moves the selection for a movement key on a screen of h rows. It
// tells if k is a movement key.
func (n *listNav) key(k tea.KeyPressMsg, km navKeys, keys []string, h int) bool {
	var by int
	switch {
	case key.Matches(k, km.up):
		by = -1
	case key.Matches(k, km.down):
		by = 1
	case key.Matches(k, km.pageUp):
		by = -h
	case key.Matches(k, km.pageDown):
		by = h
	case key.Matches(k, km.home):
		by = -maxRows
	case key.Matches(k, km.end):
		by = maxRows
	default:
		return false
	}
	if len(keys) > 0 {
		i := min(max(n.index(keys)+by, 0), len(keys)-1)
		n.cursor = keys[i]
		n.fix(keys, h)
	}
	return true
}

// secretKeys are the keys of the Secrets tab.
type secretKeys struct {
	nav          navKeys
	add, set, rm key.Binding
}

// secretsTab lists the secrets: names, scopes, kinds, guest variables and
// hosts, never values. It sets a secret with a masked input, and removes
// a secret after a question.
type secretsTab struct {
	e      *env
	list   []api.Secret
	total  int
	loaded bool
	// failed tells that the last list failed.
	failed bool
	// listing tells that a list call runs, and again that the tab must
	// list again at its end.
	listing bool
	again   bool
	// stream is the state of the event stream at the last list.
	stream *streamState
	nav    listNav
	filter string
	keyMap secretKeys
	// form is the open form, or nil.
	form *form
}

func newSecretsTab(e *env) tab {
	t := &secretsTab{e: e}
	t.keyMap = secretKeys{
		nav: newNavKeys(),
		add: key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new secret")),
		set: key.NewBinding(key.WithKeys("enter", "s"), key.WithHelp("enter/s", "set the value")),
		rm:  key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove")),
	}
	return t
}

func (t *secretsTab) title() string { return "Secrets" }

func (t *secretsTab) init() tea.Cmd { return t.load() }

// capturing tells the app to give all keys to the open form.
func (t *secretsTab) capturing() bool { return t.form != nil }

func (t *secretsTab) keys() []key.Binding {
	if t.form != nil {
		return t.form.keys()
	}
	k := t.keyMap
	return []key.Binding{k.add, k.set, k.rm}
}

func (t *secretsTab) fullKeys() []key.Binding {
	k := t.keyMap
	return append(k.nav.all(), k.add, k.set, k.rm)
}

func (t *secretsTab) setFilter(text string) {
	t.filter = text
	t.fix()
}

// load returns the command that lists the secrets. When a list runs, the
// tab lists again at its end.
func (t *secretsTab) load() tea.Cmd {
	if t.listing {
		t.again = true
		return nil
	}
	t.listing = true
	t.stream = t.e.stream
	c, ctx := t.e.c, t.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		list, err := c.ListSecrets(ctx)
		return secretsMsg{t: t, list: list, err: err}
	}
}

func (t *secretsTab) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case secretsMsg:
		if msg.t == t {
			return t.setList(msg)
		}
	case secretDoneMsg:
		if msg.t != t {
			return nil
		}
		if msg.err != nil {
			t.e.status = ""
			t.e.setError(msg.what, msg.err)
		} else {
			t.e.status = msg.done
		}
		return t.load()
	case eventsMsg:
		if secretEvent(msg.events) {
			return t.load()
		}
	case refreshMsg:
		return t.load()
	case sandboxesMsg:
		// No event tells about a new or a changed secret. Read the list
		// again after a new connection of the event stream, as the other
		// tabs do.
		if s := t.e.stream; s != nil && s.up && s != t.stream {
			return t.load()
		}
	case tea.PasteMsg:
		if t.form != nil {
			t.form.paste(msg.Content)
		}
	case tea.WindowSizeMsg:
		t.fix()
	case tea.KeyPressMsg:
		return t.key(msg)
	}
	return nil
}

// secretEvent tells if a batch of events can change the list of the
// secrets: an OAuth login or refresh on the host, or a removed sandbox,
// whose sandbox secrets go with it.
func secretEvent(evs []api.Event) bool {
	for _, ev := range evs {
		switch ev.Type {
		case events.TypeOAuthLogin, events.TypeOAuthRefresh:
			return true
		case events.TypeSandboxState:
			if state, _ := ev.Data["state"].(string); state == "removed" {
				return true
			}
		}
	}
	return false
}

// setList keeps the result of a list.
func (t *secretsTab) setList(msg secretsMsg) tea.Cmd {
	t.listing = false
	var next tea.Cmd
	if t.again {
		t.again = false
		next = t.load()
	}
	if msg.err != nil {
		if t.e.ctx.Err() == nil {
			t.failed = true
			t.e.setError("Cannot list the secrets", msg.err)
		}
		return next
	}
	list := msg.list
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		// The global secret comes before the sandbox secrets.
		if (a.Scope == scopeGlobal) != (b.Scope == scopeGlobal) {
			return a.Scope == scopeGlobal
		}
		return a.Scope < b.Scope
	})
	t.total = len(list)
	if len(list) > maxRows {
		list = list[:maxRows]
	}
	t.list = list
	t.loaded, t.failed = true, false
	t.fix()
	return next
}

// secretKey identifies a secret in the list.
func secretKey(s api.Secret) string { return s.Scope + "\x00" + s.Name }

// visible returns the secrets that match the filter.
func (t *secretsTab) visible() []api.Secret {
	if t.filter == "" {
		return t.list
	}
	f := strings.ToLower(t.filter)
	var out []api.Secret
	for _, s := range t.list {
		text := strings.Join([]string{
			termtext.OneLine(s.Name, maxText), termtext.OneLine(s.Scope, maxText), secretKind(s),
			termtext.OneLine(orEmpty(s.Store), maxText), secretList(s.Env), secretList(s.Hosts),
		}, " ")
		if strings.Contains(strings.ToLower(text), f) {
			out = append(out, s)
		}
	}
	return out
}

func (t *secretsTab) keysOf(list []api.Secret) []string {
	keys := make([]string, len(list))
	for i, s := range list {
		keys[i] = secretKey(s)
	}
	return keys
}

// selected returns the selected secret, or nil.
func (t *secretsTab) selected() *api.Secret {
	list := t.visible()
	if len(list) == 0 {
		return nil
	}
	s := list[t.nav.index(t.keysOf(list))]
	return &s
}

// tableHeight is the number of secrets on the screen. The details of the
// selected secret take the lower part of the body.
func (t *secretsTab) tableHeight() int { return max((t.e.bodyHeight-1)/2, 1) }

func (t *secretsTab) fix() { t.nav.fix(t.keysOf(t.visible()), t.tableHeight()) }

func (t *secretsTab) key(k tea.KeyPressMsg) tea.Cmd {
	if t.form != nil {
		closed, cmd := t.form.key(k)
		if closed {
			t.form = nil
		}
		return cmd
	}
	km := t.keyMap
	if t.nav.key(k, km.nav, t.keysOf(t.visible()), t.tableHeight()) {
		return nil
	}
	if key.Matches(k, km.add) {
		t.form = t.newForm(nil)
		return nil
	}
	s := t.selected()
	if s == nil {
		return nil
	}
	switch {
	case key.Matches(k, km.set):
		if h := orEmpty(s.Helper); h != "" {
			t.e.setStatus(secretText(*s) + " gets its value from the credential helper " + termtext.OneLine(h, maxText) +
				". To change it, run: sandpit secret set " + termtext.OneLine(s.Name, maxText) + " --helper HELPER --key KEY" + scopeFlag(s.Scope))
			return nil
		}
		t.form = t.newForm(s)
	case key.Matches(k, km.rm):
		t.e.ask(t.removePrompt(*s))
	}
	return nil
}

// scopeFlag returns the --sandbox or --account flag of a scope for a
// command line, or "" for the global scope. The text is clean.
func scopeFlag(scope string) string {
	if scope == scopeGlobal {
		return ""
	}
	if account, ok := scopeAccount(scope); ok {
		return " --account " + termtext.OneLine(account, maxText)
	}
	return " --sandbox " + termtext.OneLine(scope, maxText)
}

// scopeAccount returns the account of a scope. ok is false for the global
// scope and the scope of a sandbox.
func scopeAccount(scope string) (account string, ok bool) {
	return strings.CutPrefix(scope, client.AccountScope(""))
}

// secretText names a secret and its scope, for example "anthropic
// (global)". The text is clean.
func secretText(s api.Secret) string {
	return termtext.OneLine(s.Name, maxText) + " (" + termtext.OneLine(s.Scope, maxText) + ")"
}

// newForm returns the form that sets a secret. For a secret that exists
// (s is not nil), the form asks only for the value. Else it asks for the
// name, the scope and the value.
func (t *secretsTab) newForm(s *api.Secret) *form {
	value := &textField{
		label:  "Value",
		hint:   "The screen does not show the value. Paste it or type it.",
		masked: true,
		max:    maxSecretValue,
		check: func(b []byte) string {
			if len(b) == 0 {
				return "Type the value. The value cannot be empty."
			}
			return ""
		},
	}
	f := &form{submitLabel: "set the secret"}
	if s != nil {
		name, scope := s.Name, s.Scope
		f.title = "Set the value of " + secretText(*s)
		f.lines = []string{"Sandpit keeps the value in its secret store. A sandbox sees only a placeholder."}
		if s.Oauth != nil {
			f.lines = append(f.lines, "The value replaces the OAuth login of "+termtext.OneLine(name, maxText)+".")
		}
		if s.Kind == api.SecretKindCustom {
			f.lines = append(f.lines, "The host and the variables of the custom secret do not change.")
		}
		if name == awsServiceName {
			value.hint = "Paste the AWS key as JSON in the credential_process format of the AWS CLI."
		}
		f.fields = []*textField{value}
		f.submit = func(v [][]byte) tea.Cmd { return t.put(scope, name, v[0]) }
		return f
	}
	nameField := &textField{
		label: "Name",
		hint:  "A credential service, for example anthropic, or a custom secret that exists. To list the services, run: sandpit services",
		max:   maxSecretName,
		check: func(b []byte) string {
			if len(b) == 0 {
				return "Type the name of the secret."
			}
			return ""
		},
	}
	scopeField := &textField{
		label: "Scope",
		hint:  "global for all sandboxes, or the name of one sandbox.",
		max:   maxScopeName,
		check: func(b []byte) string {
			if len(b) == 0 {
				return "Type global, or the name of a sandbox."
			}
			return ""
		},
	}
	scopeField.insert(scopeGlobal)
	f.title = "Set a secret"
	f.lines = []string{
		"Sandpit keeps the value in its secret store. A sandbox sees only a placeholder.",
		"To make a custom secret, run: sandpit secret set-custom NAME --host HOST",
	}
	f.fields = []*textField{nameField, scopeField, value}
	f.submit = func(v [][]byte) tea.Cmd { return t.put(string(v[1]), string(v[0]), v[2]) }
	return f
}

// awsServiceName is the credential service whose value is an AWS key.
const awsServiceName = "aws"

// put returns the command that sets a secret. The command overwrites value
// after the call. The value is never in a message, a status or an error
// of the dashboard: the client does not put it in its errors.
func (t *secretsTab) put(scope, name string, value []byte) tea.Cmd {
	c, ctx := t.e.c, t.e.ctx
	label := termtext.OneLine(name, maxText) + " (" + termtext.OneLine(scope, maxText) + ")"
	return tea.Sequence(
		func() tea.Msg { return statusMsg{text: "Setting the secret " + label + "…"} },
		func() tea.Msg {
			defer clear(value)
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			s, err := c.PutSecret(ctx, scope, name, string(value))
			if err != nil {
				return secretDoneMsg{t: t, what: "Cannot set the secret " + label, err: err}
			}
			done := "Set the secret " + secretText(*s)
			if st := termtext.OneLine(orEmpty(s.Store), maxText); st != "" {
				done += " in the " + st + " store"
			}
			done += "."
			if s.Scope != scopeGlobal && s.Kind != api.SecretKindCustom {
				done += " A running agent reads its placeholders at start. Restart it if the service is new for the sandbox."
			}
			return secretDoneMsg{t: t, done: done}
		},
	)
}

// removePrompt returns the question before the remove of a secret.
func (t *secretsTab) removePrompt(s api.Secret) prompt {
	lines := []string{"Sandpit removes the secret from its store. The sandboxes do not get the value any more."}
	switch {
	case orEmpty(s.Helper) != "":
		lines = []string{"Sandpit removes the link to the credential helper " + termtext.OneLine(orEmpty(s.Helper), maxText) +
			". The value stays in the password manager or the secret manager of the helper."}
	case s.Oauth != nil:
		lines = append(lines, "Sandpit removes the OAuth tokens from this computer. For some services, the daemon also tells the provider to revoke them.")
	case s.Kind == api.SecretKindCustom:
		lines = append(lines, "Sandpit also removes the definition of the custom secret: the host and the variables.")
	}
	scope, name := s.Scope, s.Name
	c, ctx := t.e.c, t.e.ctx
	label := secretText(s)
	return prompt{
		question: "Remove the secret " + label + "?",
		lines:    lines,
		yesLabel: "remove",
		yes: func() tea.Msg {
			// The removal of an OAuth login can take 15 seconds, while
			// the daemon asks the provider to revoke the tokens.
			ctx, cancel := context.WithTimeout(ctx, callTimeout+revokeTime)
			defer cancel()
			if err := c.DeleteSecret(ctx, scope, name); err != nil {
				return secretDoneMsg{t: t, what: "Cannot remove the secret " + label, err: err}
			}
			return secretDoneMsg{t: t, done: "Removed the secret " + label + "."}
		},
	}
}

// revokeTime is the longest time that the daemon tries to revoke the
// tokens of an OAuth login when it removes them.
const revokeTime = 15 * time.Second

// secretKind returns the kind of a secret, as sandpit secret ls shows it:
// service, custom, or oauth for the OAuth login of a service.
func secretKind(s api.Secret) string {
	if s.Oauth != nil {
		return "oauth"
	}
	return termtext.OneLine(string(s.Kind), maxText)
}

// secretList joins a list of guest variables or hosts. The text is clean.
func secretList(l *[]string) string {
	if l == nil {
		return ""
	}
	return termtext.OneLine(strings.Join(*l, ", "), maxErrorText)
}

// Widths of the columns of the secrets table.
const (
	colSecretKind  = 7
	colStore       = 12
	colUpdated     = 16
	minScope       = 8
	maxScope       = 24
	minSecretHosts = 12
)

func (t *secretsTab) view(w, h int) string {
	if t.form != nil {
		return t.form.view(t.e.st, w, h)
	}
	st := t.e.st
	list := t.visible()
	nameW, scopeW := minName, minScope
	for _, s := range list {
		nameW = max(nameW, width(termtext.OneLine(s.Name, maxName)))
		scopeW = max(scopeW, width(termtext.OneLine(s.Scope, maxScope)))
	}
	nameW, scopeW = min(nameW, maxName), min(scopeW, maxScope)
	showUpdated := w-1-(colMarker+nameW+1+scopeW+1+colSecretKind+1+colStore+1+colUpdated+1) >= minSecretHosts
	cells := func(marker, name, scope, kind, store, updated, hosts string) string {
		s := pad(marker, colMarker) + pad(name, nameW) + " " + pad(scope, scopeW) + " " + pad(kind, colSecretKind) + " " + pad(store, colStore) + " "
		if showUpdated {
			s += pad(updated, colUpdated) + " "
		}
		return s + hosts
	}
	lines := []string{st.header.Render(truncate(cells("", "NAME", "SCOPE", "KIND", "STORE", "UPDATED", "HOSTS"), w))}
	switch {
	case !t.loaded && t.failed:
		return strings.Join(append(lines, "  Cannot list the secrets. Press r to try again."), "\n")
	case !t.loaded:
		return strings.Join(append(lines, "  Loading the secrets…"), "\n")
	case len(t.list) == 0:
		return strings.Join(append(lines, "  No secrets. Press n to set one, or run: sandpit secret set SERVICE"), "\n")
	case len(list) == 0:
		return strings.Join(append(lines, "  No secret matches the filter."), "\n")
	}
	keys := t.keysOf(list)
	sel := t.nav.index(keys)
	end := min(t.nav.offset+t.tableHeight(), len(list))
	for i := t.nav.offset; i < end; i++ {
		s := list[i]
		marker := ""
		if i == sel {
			marker = ">"
		}
		updated := "-"
		if s.UpdatedAt != nil {
			updated = localTime(*s.UpdatedAt).Format("2006-01-02 15:04")
		}
		store := termtext.OneLine(orEmpty(s.Store), maxText)
		if store == "" {
			store = "-"
		}
		line := cells(marker, termtext.OneLine(s.Name, maxText), termtext.OneLine(s.Scope, maxText), secretKind(s), store, updated, secretList(s.Hosts))
		if i == sel {
			lines = append(lines, st.selected.Render(pad(truncate(line, w), w)))
		} else {
			lines = append(lines, truncate(strings.TrimRight(line, " "), w))
		}
	}
	lines = append(lines, st.faint.Render(st.rule(w)))
	for _, l := range t.detailLines(list[sel], w) {
		if len(lines) >= h {
			break
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// detailLines render the details of a secret, never its value. All text
// from the daemon is cleaned, and each line has at most w cells.
func (t *secretsTab) detailLines(s api.Secret, w int) []string {
	st := t.e.st
	var out []string
	add := func(label, text string) {
		if text == "" {
			return
		}
		for i, l := range wrap(text, max(w-14, 10)) {
			if i == 0 {
				out = append(out, truncate(" "+pad(label, 12)+" "+l, w))
			} else {
				out = append(out, truncate(" "+strings.Repeat(" ", 13)+l, w))
			}
		}
	}
	add("Name", termtext.OneLine(s.Name, maxText))
	scope := termtext.OneLine(s.Scope, maxText)
	if account, ok := scopeAccount(s.Scope); ok {
		scope = "the account " + termtext.OneLine(account, maxText)
	} else if s.Scope != scopeGlobal {
		scope = "the sandbox " + scope
	}
	add("Scope", scope)
	add("Kind", secretKind(s))
	if p := s.Status; p != nil && p.State != api.SecretStateOk {
		text := termtext.OneLine(p.Message, maxText)
		if hint := termtext.OneLine(orEmpty(p.Hint), maxText); hint != "" {
			text += " " + hint
		}
		add("Problem", text)
	}
	add("Variables", secretList(s.Env))
	add("Hosts", secretList(s.Hosts))
	add("Store", termtext.OneLine(orEmpty(s.Store), maxText))
	add("Helper", termtext.OneLine(orEmpty(s.Helper), maxText))
	if s.UpdatedAt != nil {
		add("Updated", localTime(*s.UpdatedAt).Format("2006-01-02 15:04:05"))
	}
	if o := s.Oauth; o != nil {
		login := termtext.OneLine(o.Provider, maxText)
		if a := termtext.OneLine(orEmpty(o.AccountEmail), maxText); a != "" {
			login += ", account " + a
		}
		if o.Origin == api.SecretOAuthOriginSandbox {
			login += ", from a login in the sandbox"
		} else {
			login += ", from a login on the host"
		}
		add("OAuth", login)
		switch {
		case o.NeedsLogin:
			out = append(out, st.warn.Render(truncate(" "+pad("Token", 12)+" login needed: run sandpit secret login "+termtext.OneLine(s.Name, maxText)+scopeFlag(s.Scope), w)))
		case o.ExpiresAt != nil:
			add("Token", t.expiry(*o))
		}
	}
	return out
}

// expiry tells when the access token of an OAuth login expires. The daemon
// refreshes the token when a sandbox uses it, so an expired token is not
// an error.
func (t *secretsTab) expiry(o api.SecretOAuth) string {
	at := *o.ExpiresAt
	left := at.Sub(t.e.o.Now())
	when := localTime(at).Format("2006-01-02 15:04")
	if left <= 0 {
		return "expired at " + when + ". The daemon refreshes it when a sandbox uses it."
	}
	return "expires at " + when
}

func (t *secretsTab) info() string {
	if t.form != nil {
		return "The value does not show on the screen. Esc cancels."
	}
	if !t.loaded {
		return ""
	}
	s := count(t.total, "secret", "secrets") + ". No command shows a value."
	if t.total > len(t.list) {
		s += fmt.Sprintf(" The dashboard shows the first %d.", len(t.list))
	}
	if t.filter != "" {
		s += fmt.Sprintf(" Filter %q: %d shown.", t.filter, len(t.visible()))
	}
	return s
}

var (
	_ filterer  = (*secretsTab)(nil)
	_ fullKeyer = (*secretsTab)(nil)
	_ inputter  = (*secretsTab)(nil)
)
