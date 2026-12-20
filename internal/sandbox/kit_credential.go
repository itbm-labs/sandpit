package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm/sandpit/internal/credentials"
	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/kits"
)

// The handler of credential@1.
//
// A kit asks for a secret of the secret store of the host by its service
// name, for the install phase, the runtime phase or both
// (kits.Translation.Credentials). The value comes only from the secret
// store, so a credential helper of the store works with no change. The
// sandbox gets one credential binding for each service
// (credentials.Sandbox.EnsureKit). The proxy writes the value into the
// requests to the inject domains of the credential
// (credentials.ServiceFromKit). The guest gets only the placeholder of the
// binding, never the value. A credential with the oauth form uses the
// tokens of a login, and the guest gets only the sentinels of the kit
// (see kit_oauth.go).
//
//   - Prepare and Recreate check the requests: the form, the approval of
//     the kits and the guest variables. A recreate of a stopped sandbox
//     removes the bindings of the services that the new kits do not ask
//     for. A sandbox that runs loses them when the recreate stops it.
//   - Phase: the first policy step of each start reads the secret store
//     for the credentials of the phases that the start runs: both phases
//     before the install is complete, else only the runtime phase. A
//     required credential with no secret stops the start with the reason
//     kit_credential_missing. An optional credential with no secret is
//     skipped: it gets no guest variable, its binding stays inactive and
//     the sandbox gets a warning. An optional credential that a login in
//     the sandbox can give a value stays wired (kitCredLogin). The step
//     then puts the placeholder of a text value into the hooks that
//     declare the variable of the credential, and for a runtime
//     credential also into the environment of the workload and of each
//     exec (guestproto.KitConfig.RuntimeEnv). For a runtime credential
//     with an OAuth record, it adds the credential file of the kit to
//     the kit files (kitCredFiles). Each policy step makes
//     the bindings of its phase active and all other kit bindings
//     inactive. So the install bindings stop at the change to the runtime
//     phase, before the workload starts.
//   - Recovered: a new daemon loads a running sandbox. The bindings of the
//     phase of the kit state that have a secret, or that a login in the
//     sandbox can give a value, become active again.
//   - Stopped and Removed make all kit bindings inactive.
//
// No log, event or error of the handler gives a secret value, a
// placeholder, a header, a format or an argument value of the kits. The
// hint and the warning of a credential with no secret give the command
// that sets it, with one inject host of the credential that has no
// argument value (see kitCredSetCommand).

func init() { registerKitHandler(kitCredentialHandler{}) }

// kitCredentialHandler is the kit handler of credential@1.
type kitCredentialHandler struct{}

func (kitCredentialHandler) Types() []string { return []string{spec.CapabilityCredential} }

// kitCredWarning starts each warning of the handler. Each start replaces
// the warnings with this start.
const kitCredWarning = "The kit credential "

// kitCred is one credential request of a translation, for one phase, with
// the definition of its binding.
type kitCred struct {
	b   kits.CredentialBinding
	def credentials.Service
}

// env returns the guest variable of the credential, or "" for an
// inject-only credential.
func (c kitCred) env() string {
	if len(c.def.EnvVars) == 0 {
		return ""
	}
	return c.def.EnvVars[0]
}

// kitCredStart is the credential plan of one start: the definitions that
// each phase makes active.
type kitCredStart struct {
	kr    *kitRun
	wired map[string][]credentials.Service
}

// kitCredStarts holds the credential plan of the current start of each
// sandbox.
var kitCredStarts struct {
	mu sync.Mutex
	m  map[*entry]*kitCredStart
}

func setKitCredStart(e *entry, st *kitCredStart) {
	kitCredStarts.mu.Lock()
	defer kitCredStarts.mu.Unlock()
	if kitCredStarts.m == nil {
		kitCredStarts.m = map[*entry]*kitCredStart{}
	}
	kitCredStarts.m[e] = st
}

func kitCredStartOf(e *entry) *kitCredStart {
	kitCredStarts.mu.Lock()
	defer kitCredStarts.mu.Unlock()
	return kitCredStarts.m[e]
}

// takeKitCredStart removes the credential plan of e and returns it, or
// nil.
func takeKitCredStart(e *entry) *kitCredStart {
	kitCredStarts.mu.Lock()
	defer kitCredStarts.mu.Unlock()
	st := kitCredStarts.m[e]
	delete(kitCredStarts.m, e)
	return st
}

// kitCredPrune holds the sandboxes that lose kit bindings at the next stop
// (see Recreate), each with its manager and the services to keep.
var kitCredPrune struct {
	mu sync.Mutex
	m  map[*entry]kitCredKeep
}

type kitCredKeep struct {
	m        *manager
	services []string
}

func setKitCredPrune(e *entry, k kitCredKeep) {
	kitCredPrune.mu.Lock()
	defer kitCredPrune.mu.Unlock()
	if kitCredPrune.m == nil {
		kitCredPrune.m = map[*entry]kitCredKeep{}
	}
	kitCredPrune.m[e] = k
}

func takeKitCredPrune(e *entry) (kitCredKeep, bool) {
	kitCredPrune.mu.Lock()
	defer kitCredPrune.mu.Unlock()
	k, ok := kitCredPrune.m[e]
	delete(kitCredPrune.m, e)
	return k, ok
}

// Prepare checks the credential requests of a new sandbox. The bindings
// come at the first start, because the create sets the credential state
// of the sandbox after the handlers. A credential with no secret gives a
// warning here, and an error or a skip at the start.
func (kitCredentialHandler) Prepare(_ context.Context, kc *kitCreate) error {
	creds, warnings, err := checkKitCredentials(kc.sb.Name, kc.tr, planSurface(kc.plan))
	if err != nil {
		return err
	}
	m := kc.m
	private := kitArgValues(kc.comp)
	for _, c := range creds {
		if v, err := m.kitCredValueOf(kc.sb.Name, c); err != nil || v.has() {
			continue
		}
		w := kitCredWarning + c.b.Service + " has no secret. "
		switch {
		case c.b.Credential.OAuth != nil:
			if c.b.Required {
				w += "The sandbox cannot start without it."
			} else {
				w += "It is optional, so the kits start without it."
			}
			if help := kitCredOAuthHelp(c, kc.sb.Name, private, false); help != "" {
				w += " " + help
			}
		case c.b.Required:
			w += "The sandbox cannot start without it. Set it with: " + kitCredSetCommand(c, kc.sb.Name, private)
		default:
			w += "It is optional, so the kits start without it. To use it, set it before the start: " + kitCredSetCommand(c, kc.sb.Name, private)
		}
		if !slices.Contains(warnings, w) {
			warnings = append(warnings, w)
		}
	}
	m.setKitCredWarnings(kc.e, warnings)
	return nil
}

// Recreate checks the credential requests of the new kits. For a stopped
// sandbox, the bindings of the services that the new kits do not ask for
// go at once. A sandbox that runs keeps them until the recreate stops it
// (Stopped), because the recreate can fail before it stops the sandbox.
// The next start makes the bindings of new services.
func (kitCredentialHandler) Recreate(_ context.Context, kc *kitCreate, _ *kits.KitState) error {
	takeKitCredPrune(kc.e)
	var creds []kitCred
	if kc.tr != nil {
		var err error
		if creds, _, err = checkKitCredentials(kc.sb.Name, kc.tr, planSurface(kc.plan)); err != nil {
			return err
		}
	}
	keep := kitCredServices(creds)
	if kc.sb.State == StateRunning || kc.sb.State == StateStarting {
		setKitCredPrune(kc.e, kitCredKeep{m: kc.m, services: keep})
		return nil
	}
	return kc.m.ensureKitBindings(kc.e, keep)
}

// Phase applies the credentials of one phase. The first policy step of a
// start reads the secret store, makes the bindings and fills the guest
// variables (startKitCredentials). Each step then makes the bindings of
// its phase active and the other kit bindings inactive.
func (kitCredentialHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	st := kitCredStartOf(kr.e)
	if st == nil || st.kr != kr {
		var err error
		if st, err = kr.m.startKitCredentials(kr); err != nil {
			return err
		}
	}
	return kr.m.activateKitCredentials(kr.e, st.wired[phase])
}

// Recovered makes the bindings of the phase of the kit state active again
// after a daemon restart. The guest kept its variables and its files, so
// only the bindings change. A credential with no secret now stays
// inactive, except a credential that a login in the sandbox can give a
// value: the proxy must own its token endpoint.
func (kitCredentialHandler) Recovered(_ context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine, and the caller holds the operation lock of e.
	kr := e.kitRun
	if kr == nil {
		return newError(CodeInternal, "", "the kits of a recovered sandbox have no restored state")
	}
	m := kr.m
	creds, _, err := checkKitCredentials(kr.sb.Name, kr.tr, kr.state.Surface)
	if err != nil {
		return err
	}
	if err := m.ensureKitBindings(e, kitCredServices(creds)); err != nil {
		return err
	}
	phase := kitStartPhase(kr)
	st := &kitCredStart{kr: kr, wired: map[string][]credentials.Service{}}
	for _, c := range creds {
		v, err := m.kitCredValueOf(kr.sb.Name, c)
		if err != nil {
			return kitCredStoreError(kr.sb.Name, c.b.Service)
		}
		if v.has() || kitCredLogin(c) {
			st.wired[c.b.Phase] = append(st.wired[c.b.Phase], c.def)
		}
	}
	setKitCredStart(e, st)
	return m.activateKitCredentials(e, st.wired[phase])
}

func (kitCredentialHandler) Started(context.Context, *entry) error { return nil }

// Stopped makes the kit bindings inactive, and removes the bindings that a
// recreate does not keep (see Recreate). Only a policy step or Recovered
// makes a binding active, and each one records the plan of the start
// (kitCredStart): with no plan, no binding is active.
func (kitCredentialHandler) Stopped(e *entry) {
	if st := takeKitCredStart(e); st != nil {
		st.kr.m.deactivateKitCredentials(e)
	}
	if k, ok := takeKitCredPrune(e); ok {
		if err := k.m.ensureKitBindings(e, k.services); err != nil {
			k.m.log.Warn("cannot remove the kit credential bindings of a sandbox", "sandbox", k.m.sandboxName(e))
		}
		k.m.deactivateKitCredentials(e)
	}
}

// Removed makes the kit bindings inactive. The bindings go with the
// sandbox.
func (kitCredentialHandler) Removed(e *entry) {
	if st := takeKitCredStart(e); st != nil {
		st.kr.m.deactivateKitCredentials(e)
	}
	takeKitCredPrune(e)
}

// deactivateKitCredentials makes each kit binding of the sandbox of e
// inactive. Each copy of the credential state shares the activation, so
// the proxy sees the change at once.
func (m *manager) deactivateKitCredentials(e *entry) {
	m.mu.Lock()
	creds := e.sb.Creds
	m.mu.Unlock()
	creds.DeactivateKit()
}

// sandboxName returns the name of the sandbox of e.
func (m *manager) sandboxName(e *entry) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.sb.Name
}

// checkKitCredentials checks the credential requests of tr against the
// approved surface, and returns the definitions of their bindings. A
// request with oauth passthrough is an error when it is required, and a
// warning when it is optional. A credential file that Sandpit cannot
// write is an error. name is the name of the sandbox, for the texts.
func checkKitCredentials(name string, tr *kits.Translation, surface spec.Surface) ([]kitCred, []string, error) {
	if tr == nil {
		return nil, nil, nil
	}
	var out []kitCred
	var warnings []string
	// vars holds the service of each guest variable in each phase.
	vars := map[string]map[string]string{}
	for _, b := range tr.Credentials {
		if !kitCredCovered(surface, b.Service, b.Phase) {
			return nil, nil, &Error{
				Code:    CodeForbidden,
				Reason:  ReasonKitApprovalRequired,
				Message: "the approval of the kits of sandbox " + name + " does not cover the credential " + cleanText(b.Service, maxErrText) + " in the " + b.Phase + " phase",
				Hint:    kitRecreateHint(name),
			}
		}
		def, err := credentials.ServiceFromKit(b.Kit, b.Credential, b.Phase)
		switch {
		case errors.Is(err, credentials.ErrKitOAuth) && b.Required:
			return nil, nil, &Error{
				Code:    CodeUnavailable,
				Reason:  ReasonKitCapabilityUnsupported,
				Message: "sandbox " + name + ": " + cleanText(err.Error(), maxErrText),
				Hint:    "Use kits that do not ask for oauth passthrough, or turn the capability off: --reject-capability credential@1",
			}
		case errors.Is(err, credentials.ErrKitOAuth):
			w := kitCredWarning + b.Service + " asks for oauth passthrough, which Sandpit refuses, because the real token would go into the sandbox. It is optional, so the kits start without it."
			if !slices.Contains(warnings, w) {
				warnings = append(warnings, w)
			}
			continue
		case err != nil:
			return nil, nil, &Error{
				Code:    CodeConflict,
				Reason:  ReasonKitInvalid,
				Message: "sandbox " + name + ": " + cleanText(err.Error(), maxErrText),
				Hint:    kitRecreateHint(name),
			}
		}
		if o := b.Credential.OAuth; o != nil && o.CredentialFile != nil && b.Phase == kits.PhaseRuntime {
			if err := credentials.CheckKitCredentialFile(def, o.CredentialFile); err != nil {
				return nil, nil, &Error{
					Code:    CodeConflict,
					Reason:  ReasonKitInvalid,
					Message: "sandbox " + name + ": the kit credential " + cleanText(b.Service, maxErrText) + ": " + cleanText(err.Error(), maxErrText),
					Hint:    kitRecreateHint(name),
				}
			}
		}
		c := kitCred{b: b, def: def}
		if v := c.env(); v != "" {
			if vars[b.Phase] == nil {
				vars[b.Phase] = map[string]string{}
			}
			if other, ok := vars[b.Phase][v]; ok && other != b.Service {
				return nil, nil, &Error{
					Code:    CodeConflict,
					Reason:  ReasonKitInvalid,
					Message: "the kit credentials " + other + " and " + b.Service + " of sandbox " + name + " use the same guest variable in the " + b.Phase + " phase",
					Hint:    kitRecreateHint(name),
				}
			}
			vars[b.Phase][v] = b.Service
		}
		out = append(out, c)
	}
	return out, warnings, nil
}

// planSurface returns the surface of a plan. With no plan, the surface is
// empty, so that no credential is covered.
func planSurface(p *kits.Plan) spec.Surface {
	if p == nil {
		return spec.Surface{}
	}
	return p.Surface
}

// kitCredCovered tells if the surface has the credential service in the
// phase.
func kitCredCovered(s spec.Surface, service, phase string) bool {
	switch phase {
	case kits.PhaseInstall:
		return slices.Contains(s.CredentialsInstall, service)
	case kits.PhaseRuntime:
		return slices.Contains(s.CredentialsRuntime, service)
	}
	return false
}

// kitCredServices returns the services of creds, sorted, each one time.
func kitCredServices(creds []kitCred) []string {
	out := make([]string, 0, len(creds))
	for _, c := range creds {
		out = append(out, c.b.Service)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// kitCredSetCommand returns the command that stores the secret of the
// credential c of the sandbox name. A built-in service takes "secret
// set". Another name needs a custom secret, and "secret set-custom" needs
// one host: the first inject host of c that has no wildcard and no
// argument value of the kits (private), or HOST. An argument value can be
// private, and the command goes into a warning and a hint. The command
// makes the custom secret for this sandbox only, so that no other sandbox
// gets its guest variable. In the kit sandbox, the kit credential shadows
// the custom secret, so the value goes only where and when the kits ask
// for it.
func kitCredSetCommand(c kitCred, name string, private []string) string {
	if _, ok := credentials.LookupService(c.b.Service); ok {
		return "sandpit secret set " + c.b.Service
	}
	host := "HOST"
	for _, h := range c.def.Hosts {
		if !strings.Contains(h, "*") && !kitHasPrivate(h, private) {
			host = cleanText(h, maxErrText)
			break
		}
	}
	return "sandpit secret set-custom " + c.b.Service + " --host " + host + " --sandbox " + name
}

// kitArgValues returns the argument values of the kits of comp, in lower
// case. They can be private: no text of the handler repeats them.
func kitArgValues(comp *kits.Composition) []string {
	if comp == nil {
		return nil
	}
	var out []string
	for _, r := range comp.Refs {
		for _, v := range r.Args {
			if v != "" {
				out = append(out, strings.ToLower(v))
			}
		}
	}
	return out
}

// kitHasPrivate tells if the host h has one of the private values.
func kitHasPrivate(h string, private []string) bool {
	h = strings.ToLower(h)
	for _, v := range private {
		if strings.Contains(h, v) {
			return true
		}
	}
	return false
}

// kitCredStoreError is the error for a secret store that fails. The
// text of the store error is not in it.
func kitCredStoreError(name, service string) *Error {
	return newError(CodeUnavailable, "Run: sandpit doctor",
		"cannot read the secret store for the kit credential %s of sandbox %s", service, name)
}

// startKitCredentials is the credential part of the first policy step of
// a start: it reads the secret store, makes the bindings, sets the
// warnings and puts the placeholders into the guest config of the start.
func (m *manager) startKitCredentials(kr *kitRun) (*kitCredStart, error) {
	name := kr.sb.Name
	creds, warnings, err := checkKitCredentials(name, kr.tr, kr.state.Surface)
	if err != nil {
		return nil, err
	}
	// A start after a complete install runs only the runtime phase, so it
	// needs no install credential.
	phases := []string{kits.PhaseRuntime}
	if kitStartPhase(kr) == kits.PhaseInstall {
		phases = append(phases, kits.PhaseInstall)
	}
	private := kitArgValues(kr.comp)
	var wired []kitWired
	var skipped []string
	for _, c := range creds {
		if !slices.Contains(phases, c.b.Phase) {
			continue
		}
		v, err := m.kitCredValueOf(name, c)
		switch {
		case err != nil:
			return nil, kitCredStoreError(name, c.b.Service)
		case v.has():
			wired = append(wired, kitWired{c: c, v: v})
		case c.b.Required:
			hint := "Set the secret, then start the sandbox again: " + kitCredSetCommand(c, name, private)
			if c.b.Credential.OAuth != nil {
				hint = kitCredOAuthHelp(c, name, private, true)
			}
			return nil, &Error{
				Code:    CodeConflict,
				Reason:  ReasonKitCredentialMissing,
				Message: "the kit credential " + c.b.Service + " of sandbox " + name + " has no secret",
				Hint:    hint,
			}
		case c.b.Credential.OAuth != nil:
			w := kitCredWarning + c.b.Service + " has no secret. It is optional, so the kits start without it."
			if help := kitCredOAuthHelp(c, name, private, true); help != "" {
				w += " " + help
			}
			if kitCredLogin(c) {
				// The proxy owns the token endpoint, so that a login in
				// the sandbox gives the guest only the sentinels.
				wired = append(wired, kitWired{c: c})
			}
			if !slices.Contains(warnings, w) {
				warnings = append(warnings, w)
				if !kitCredLogin(c) {
					skipped = append(skipped, c.b.Service)
				}
			}
		default:
			w := kitCredWarning + c.b.Service + " has no secret. It is optional, so the kits start without it. To use it, set it and start the sandbox again: " + kitCredSetCommand(c, name, private)
			if !slices.Contains(warnings, w) {
				warnings = append(warnings, w)
				skipped = append(skipped, c.b.Service)
			}
		}
	}
	files, fileWarnings, err := m.kitCredFiles(kr, wired)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, fileWarnings...)
	if err := m.ensureKitBindings(kr.e, kitCredServices(creds)); err != nil {
		return nil, err
	}
	m.setKitCredWarnings(kr.e, warnings)
	if len(skipped) > 0 {
		m.log.Info("the optional kit credentials have no secret and are skipped", "sandbox", name, "services", skipped)
	}

	st := &kitCredStart{kr: kr, wired: map[string][]credentials.Service{}}
	env := map[string]map[string]string{kits.PhaseInstall: {}, kits.PhaseRuntime: {}}
	m.mu.Lock()
	state := kr.e.sb.Creds
	m.mu.Unlock()
	for _, w := range wired {
		c := w.c
		st.wired[c.b.Phase] = append(st.wired[c.b.Phase], c.def)
		v := c.env()
		if v == "" || !w.v.text {
			// An OAuth record gets no guest variable: the variable of
			// the apiKey form would make the agent use an API key.
			continue
		}
		p, ok := state.KitPlaceholder(c.b.Service)
		if !ok {
			return nil, newError(CodeInternal, "", "sandbox %s has no binding for the kit credential %s", name, c.b.Service)
		}
		env[c.b.Phase][v] = p
	}
	cfg := &kr.tr.Config
	kitCredHookEnv(cfg.Install, kr.tr.InstallEnv, env[kits.PhaseInstall])
	kitCredHookEnv(cfg.Startup, kr.tr.StartupEnv, env[kits.PhaseRuntime])
	if len(env[kits.PhaseRuntime]) > 0 {
		if cfg.RuntimeEnv == nil {
			cfg.RuntimeEnv = map[string]string{}
		}
		for k, v := range env[kits.PhaseRuntime] {
			cfg.RuntimeEnv[k] = v
		}
	}
	for _, f := range files {
		cfg.Files = kitPutFile(cfg.Files, f)
	}
	if err := cfg.Validate(); err != nil {
		return nil, &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(name),
			Message: "the guest variables or the credential files of the kit credentials of sandbox " + name + " do not fit in the kit configuration"}
	}
	setKitCredStart(kr.e, st)
	return st, nil
}

// kitCredHookEnv gives each hook that declares a variable of env the
// value of env, in place of a value that the hook has. declared are the
// variables that each hook declares, in the order of the hooks.
func kitCredHookEnv(hooks []guestproto.KitHook, declared [][]string, env map[string]string) {
	if len(env) == 0 {
		return
	}
	for i := range hooks {
		if i >= len(declared) {
			return
		}
		for _, name := range declared[i] {
			v, ok := env[name]
			if !ok {
				continue
			}
			hooks[i].Env = slices.DeleteFunc(hooks[i].Env, func(item string) bool { return strings.HasPrefix(item, name+"=") })
			hooks[i].Env = append(hooks[i].Env, name+"="+v)
		}
	}
}

// ensureKitBindings makes the kit bindings of the sandbox of e fit
// services (credentials.Sandbox.EnsureKit), and writes the state when a
// binding changed. It changes a copy of the credential state, so that a
// snapshot of before does not change.
func (m *manager) ensureKitBindings(e *entry, services []string) error {
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return nil
	}
	creds := &credentials.Sandbox{Name: e.sb.Name, Bindings: []credentials.Binding{}}
	if e.sb.Creds != nil {
		creds.Bindings = slices.Clone(e.sb.Creds.Bindings)
	}
	changed, err := creds.EnsureKit(services)
	if err == nil && changed {
		e.sb.Creds = creds
	}
	name := e.sb.Name
	m.mu.Unlock()
	if err != nil {
		return newError(CodeInternal, "", "sandbox %s: the kit credentials cannot have a binding", name)
	}
	if !changed {
		return nil
	}
	if err := m.save(e); err != nil {
		m.log.Warn("cannot write the sandbox state", "sandbox", name, "err", err)
	}
	return nil
}

// activateKitCredentials makes the kit bindings of defs active and all
// other kit bindings of the sandbox of e inactive.
func (m *manager) activateKitCredentials(e *entry, defs []credentials.Service) error {
	m.mu.Lock()
	creds, name := e.sb.Creds, e.sb.Name
	m.mu.Unlock()
	if creds == nil {
		if len(defs) == 0 {
			return nil
		}
		return newError(CodeInternal, "", "sandbox %s has no credential state for its kit credentials", name)
	}
	if err := creds.ActivateKit(defs); err != nil {
		return newError(CodeInternal, "", "sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	return nil
}

// setKitCredWarnings replaces the kit credential warnings of the sandbox
// of e with warnings.
func (m *manager) setKitCredWarnings(e *entry, warnings []string) {
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return
	}
	before := len(e.sb.Warnings)
	kept := slices.DeleteFunc(slices.Clone(e.sb.Warnings), func(w string) bool { return strings.HasPrefix(w, kitCredWarning) })
	changed := len(kept) != before
	for _, w := range warnings {
		w = cleanText(w, maxErrText)
		kept = append(kept, w)
		changed = true
	}
	if changed {
		e.sb.Warnings = kept
	}
	m.mu.Unlock()
}
