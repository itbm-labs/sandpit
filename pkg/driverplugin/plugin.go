package driverplugin

import (
	"context"
	"errors"
	"os"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

// The go-plugin handshake of a driver plug-in. go-plugin refuses a program
// that does not give this cookie and this protocol version.
const (
	// MagicCookieKey is the name of the environment variable that the
	// daemon sets when it starts a plug-in.
	MagicCookieKey = "SANDPIT_DRIVER_PLUGIN"
	// MagicCookieValue is the value of MagicCookieKey. It only tells a
	// plug-in that the daemon started it; it is not a secret.
	MagicCookieValue = "5e1d8f4c2b7a49e0b3c6d9a1f0e8b2c7"
	// PluginName is the name of the plug-in in the go-plugin plug-in set.
	PluginName = "driver"
)

// Handshake is the go-plugin handshake of a driver plug-in.
var Handshake = plugin.HandshakeConfig{
	ProtocolVersion:  ProtocolVersion,
	MagicCookieKey:   MagicCookieKey,
	MagicCookieValue: MagicCookieValue,
}

// Plugin is the go-plugin plug-in of a driver. It supports only gRPC.
type Plugin struct {
	plugin.NetRPCUnsupportedPlugin
	// Driver is the driver that the plug-in serves. A daemon leaves it
	// nil.
	Driver Driver
}

var _ plugin.GRPCPlugin = (*Plugin)(nil)

// GRPCServer registers the driver on the gRPC server of the plug-in.
func (p *Plugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	if p.Driver == nil {
		return errors.New("the plug-in has no driver to serve")
	}
	driverpb.RegisterDriverServiceServer(s, newServer(p.Driver))
	return nil
}

// GRPCClient returns a *Client on the connection to the plug-in.
func (p *Plugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return NewClient(c), nil
}

// HostPlugins returns the plug-in set of a daemon: PluginName, whose
// Dispense gives a *Client.
func HostPlugins() plugin.PluginSet {
	return plugin.PluginSet{PluginName: &Plugin{}}
}

// DialOptions returns the gRPC dial options of a daemon: the message size
// limits (ClientConfig.GRPCDialOptions). Client also sets these limits on
// each call.
func DialOptions() []grpc.DialOption {
	return []grpc.DialOption{grpc.WithDefaultCallOptions(
		grpc.MaxCallRecvMsgSize(MaxReplySize),
		grpc.MaxCallSendMsgSize(MaxRequestSize),
	)}
}

// ServerOptions returns the gRPC server options of a plug-in: the message
// size limits.
func ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaxRequestSize),
		grpc.MaxSendMsgSize(MaxReplySize),
	}
}

// NewServeConfig returns the go-plugin configuration that Serve uses. A
// test can set its Test field to run the plug-in in its own process.
func NewServeConfig(d Driver) *plugin.ServeConfig {
	return &plugin.ServeConfig{
		HandshakeConfig: Handshake,
		Plugins:         plugin.PluginSet{PluginName: &Plugin{Driver: d}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts, ServerOptions()...)...)
		},
		// The log of go-plugin goes to the standard error of the
		// plug-in, which the daemon reads as JSON lines.
		Logger: hclog.New(&hclog.LoggerOptions{
			Name:       "driver-plugin",
			Level:      hclog.Info,
			Output:     os.Stderr,
			JSONFormat: true,
		}),
	}
}

// Serve serves the driver d over go-plugin. Call it in the main function
// of the plug-in program. It returns when the daemon stops the plug-in.
// A program that the daemon did not start writes a message and exits
// with status 1.
func Serve(d Driver) {
	if d == nil {
		panic("driverplugin: Serve needs a driver")
	}
	plugin.Serve(NewServeConfig(d))
}
