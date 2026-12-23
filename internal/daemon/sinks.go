package daemon

import (
	"context"
	"log/slog"
	"os"
	"os/user"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/ocsf"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/sinks"
	"github.com/itbm-labs/sandpit/internal/version"
)

// The event sinks of the daemon (package sinks): the sinks of the setting
// event_sinks and the sinks of the organisation policy. The daemon sends
// the events itself, not through the gateway. The organisation sinks come
// first and are locked: a sink of the settings with the same name does
// not run.
//
// The daemon applies the sinks at its start, at each reload (SIGHUP) and
// at each change of the organisation policy (an org.policy event). While
// the organisation policy is not valid or expired, the sinks of the last
// valid bundle keep running, so that the organisation still gets the
// events. When the bundle is removed, its sinks stop.
//
// The credential headers of the otlp and http sinks are in the secret
// store (scope system). A sink of the settings and an organisation sink
// with the same name have separate credentials: sink-<name> and
// org-sink-<name>. So the credential of the user never goes to the
// endpoint of the organisation, and the reverse. No log message holds a
// value.

// sinkCloseTimeout is how long the sinks can send the events that wait
// when the daemon stops.
const sinkCloseTimeout = 3 * time.Second

// sinkOrg is the organisation policy for the event sinks. *orgPolicy
// implements it.
type sinkOrg interface {
	Current() (*orgpolicy.Bundle, orgpolicy.Status)
	Constraints() *orgpolicy.Constraints
}

// sinkOptions configure the event sinks.
type sinkOptions struct {
	// Bus is the event bus. It is required.
	Bus *events.Bus
	// Store is the secret store with the sink credentials.
	Store secrets.Store
	// Settings returns the current settings.
	Settings func() config.Settings
	// Log gets the messages. Nil discards them.
	Log *slog.Logger
}

// eventSinks runs the event sinks. It implements server.SinkService.
type eventSinks struct {
	m        *sinks.Manager
	store    secrets.Store
	settings func() config.Settings
	log      *slog.Logger

	// org is the organisation policy, or nil until setOrg.
	org atomic.Pointer[sinkOrg]

	// mu orders apply.
	mu sync.Mutex
	// orgSinks are the sinks of the last valid organisation policy.
	orgSinks []config.EventSink
	// replaced are the names of the settings sinks that the organisation
	// sinks replace, as apply logged them last.
	replaced []string

	// unsubscribe ends the subscription to the org.policy events, and
	// watched is closed when the watch ends.
	unsubscribe func()
	watched     chan struct{}
}

// newEventSinks starts the sinks of the settings. Call setOrg to add the
// sinks of the organisation policy, and close to stop.
func newEventSinks(o sinkOptions) (*eventSinks, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	es := &eventSinks{store: o.Store, settings: o.Settings, log: o.Log}
	m, err := sinks.New(sinks.Options{
		Bus:     o.Bus,
		Log:     o.Log,
		Senders: sinks.Senders(sinks.SenderOptions{Credentials: sinks.StoreCredentials(o.Store), Log: o.Log}),
		Formats: sinks.Formats(es.ocsfMeta),
	})
	if err != nil {
		return nil, err
	}
	es.m = m
	ch, unsubscribe := o.Bus.Subscribe(events.Filter{Types: []string{events.TypeOrgPolicy}})
	es.unsubscribe, es.watched = unsubscribe, make(chan struct{})
	go func() {
		defer close(es.watched)
		// The event tells that the organisation policy changed. apply
		// reads the new state itself.
		for range ch {
			es.apply()
		}
	}()
	es.apply()
	return es, nil
}

// setOrg adds the sinks of the organisation policy.
func (es *eventSinks) setOrg(org sinkOrg) {
	es.org.Store(&org)
	es.apply()
}

// apply sets the sinks of the current settings and of the organisation
// policy. A sink that did not change keeps running.
func (es *eventSinks) apply() {
	es.mu.Lock()
	defer es.mu.Unlock()
	specs, replaced := sinks.Specs(es.settings().EventSinks, es.orgSinksLocked())
	if !slices.Equal(replaced, es.replaced) {
		es.replaced = replaced
		if len(replaced) > 0 {
			es.log.Warn("event sinks: the organisation policy has sinks with the names of sinks in the settings; only the sinks of the organisation run",
				"sinks", replaced)
		}
	}
	es.m.Apply(specs)
}

// orgSinksLocked returns the sinks of the organisation policy. The caller
// holds es.mu.
func (es *eventSinks) orgSinksLocked() []config.EventSink {
	p := es.org.Load()
	if p == nil {
		return nil
	}
	c := (*p).Constraints()
	switch {
	case c == nil:
		// There is no organisation policy.
		es.orgSinks = nil
	case c.FailClosed():
		// Keep the sinks of the last valid bundle.
	default:
		es.orgSinks = slices.Clone(c.Sinks)
	}
	return es.orgSinks
}

// close stops the watch and the sinks. The sinks get sinkCloseTimeout to
// send the events that wait.
func (es *eventSinks) close() {
	es.unsubscribe()
	<-es.watched
	ctx, cancel := context.WithTimeout(context.Background(), sinkCloseTimeout)
	defer cancel()
	es.m.Close(ctx)
}

// SinkStatus implements server.SinkService.
func (es *eventSinks) SinkStatus() []sinks.Status { return es.m.Status() }

// SetSinkCredential implements server.SinkService. The headers are the
// credential of the sink that has the name now: of the organisation sink
// when there is one, else of the sink of the settings. No headers remove
// that credential. When no sink has the name, no headers remove both
// credentials of the name, and headers set the credential of a sink of
// the settings. The error never holds a header value.
func (es *eventSinks) SetSinkCredential(name string, headers map[string]string) error {
	// es.mu orders the change with apply, so that the owner is the owner
	// of the sink that runs.
	es.mu.Lock()
	defer es.mu.Unlock()
	org, found := false, false
	for _, st := range es.m.Status() {
		if st.Name == name {
			org, found = st.Locked, true
			break
		}
	}
	if !found && len(headers) == 0 {
		if err := sinks.SetCredential(es.store, name, true, nil); err != nil {
			return err
		}
	}
	return sinks.SetCredential(es.store, name, org, headers)
}

// sinkHostname and sinkUser are the host name and the user name of the
// daemon in the OCSF records of the sinks. They are read one time.
var (
	sinkHostname = sync.OnceValue(func() string {
		h, err := os.Hostname()
		if err != nil {
			return ""
		}
		return h
	})
	sinkUser = sync.OnceValue(func() string {
		u, err := user.Current()
		if err != nil {
			return ""
		}
		return u.Username
	})
)

// ocsfMeta returns the facts about the daemon for the OCSF records of the
// sinks, as the OCSF export of the API gives them. A verified bundle of
// the organisation policy gives its name and serial number.
func (es *eventSinks) ocsfMeta() ocsf.Meta {
	m := ocsf.Meta{Hostname: sinkHostname(), Version: version.Version, User: sinkUser()}
	if p := es.org.Load(); p != nil {
		if _, st := (*p).Current(); st.State == orgpolicy.StateActive || st.State == orgpolicy.StateExpired {
			m.OrgPolicy, m.OrgSerial = st.Name, st.Serial
		}
	}
	return m
}
