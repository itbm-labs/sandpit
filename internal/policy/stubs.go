package policy

import (
	"context"
	"net/netip"
	"time"
)

// This file holds the stubs of the implementation. Replace each stub.

type engine struct{}

func parseFile(data []byte) (*File, error)                 { panic("unimplemented") }
func marshalFile(f *File) ([]byte, error)                  { panic("unimplemented") }
func newEngine(opts Options) (*Engine, error)              { panic("unimplemented") }
func (e *engine) decide(context.Context, Request) Decision { panic("unimplemented") }
func (e *engine) dnsAllowed(sandbox, name string) bool     { panic("unimplemented") }
func (e *engine) intercept(sandbox, host string, port uint16) bool {
	panic("unimplemented")
}
func (e *engine) preset() Preset                        { panic("unimplemented") }
func (e *engine) setPreset(Preset) error                { panic("unimplemented") }
func presetVersion() string                             { panic("unimplemented") }
func (e *engine) rules(string, bool) []Rule             { panic("unimplemented") }
func (e *engine) addRule(Rule) (Rule, error)            { panic("unimplemented") }
func (e *engine) removeRule(string) error               { panic("unimplemented") }
func (e *engine) removeScope(string) error              { panic("unimplemented") }
func (e *engine) setTemplateRules(string, []Rule) error { panic("unimplemented") }
func (e *engine) forgetSandbox(string) error            { panic("unimplemented") }
func (e *engine) reload() error                         { panic("unimplemented") }
func isPrivate(netip.Addr) bool                         { panic("unimplemented") }
func parsePattern(string) (Pattern, error)              { panic("unimplemented") }
func (p Pattern) matchHost(string, uint16) bool         { panic("unimplemented") }
func (p Pattern) matchIP(netip.Addr, uint16) bool       { panic("unimplemented") }
func (p Pattern) couldMatchName(string) bool            { panic("unimplemented") }

func newExecHook(string, time.Duration) DecisionHook { panic("unimplemented") }
func newHTTPHook(string, time.Duration) DecisionHook { panic("unimplemented") }
