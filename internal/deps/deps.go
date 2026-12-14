//go:build tools

// Package deps keeps new Go modules in go.mod and go.sum before a Sandpit
// package uses them. Each blank import holds one package of a module, so
// that a change that starts to use the module does not change go.mod or
// go.sum.
//
// The build tag tools keeps this package out of each build. So the Sandpit
// programs do not link these modules until a package imports them. "go mod
// tidy" reads the files of all build tags, so it keeps the modules.
//
// Remove this package when each module has a user. Then run "go mod tidy".
// The command must make no change.
package deps

import (
	// Organisation policy bundles: minisign signatures.
	_ "aead.dev/minisign"

	// The terminal dashboard (sandpit tui) and its tests.
	_ "charm.land/bubbles/v2/help"
	_ "charm.land/bubbles/v2/key"
	_ "charm.land/bubbles/v2/list"
	_ "charm.land/bubbles/v2/paginator"
	_ "charm.land/bubbles/v2/spinner"
	_ "charm.land/bubbles/v2/table"
	_ "charm.land/bubbles/v2/textarea"
	_ "charm.land/bubbles/v2/textinput"
	_ "charm.land/bubbles/v2/viewport"
	_ "charm.land/bubbletea/v2"
	_ "charm.land/lipgloss/v2"
	_ "github.com/charmbracelet/x/exp/teatest/v2"

	// The colour profile of the dashboard (NO_COLOR and TERM=dumb).
	_ "github.com/charmbracelet/colorprofile"

	// Kits: the library of the Kit Specification v3.
	_ "github.com/docker/sandbox-kit-spec/v3/assemble"
	_ "github.com/docker/sandbox-kit-spec/v3/fetch"
	_ "github.com/docker/sandbox-kit-spec/v3/load"
	_ "github.com/docker/sandbox-kit-spec/v3/resolve"
	_ "github.com/docker/sandbox-kit-spec/v3/spec"

	// Driver plug-ins. The client and server configurations of go-plugin
	// take a go-hclog logger.
	_ "github.com/hashicorp/go-hclog"
	_ "github.com/hashicorp/go-plugin"

	// The MCP gateway, its OAuth logins and sandpit mcp serve.
	_ "github.com/modelcontextprotocol/go-sdk/auth"
	_ "github.com/modelcontextprotocol/go-sdk/jsonrpc"
	_ "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "github.com/modelcontextprotocol/go-sdk/oauthex"

	// The OAuth token types that the auth package of go-sdk uses in its
	// API.
	_ "golang.org/x/oauth2"

	// The SFTP server of the SSH endpoint in the guest agent. The SSH
	// server comes from golang.org/x/crypto/ssh, which is not new.
	_ "github.com/pkg/sftp"

	// Event sinks: OpenTelemetry logs over HTTP and gRPC.
	_ "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	_ "go.opentelemetry.io/proto/otlp/common/v1"
	_ "go.opentelemetry.io/proto/otlp/logs/v1"
	_ "go.opentelemetry.io/proto/otlp/resource/v1"

	// gRPC and protocol buffers: driver plug-ins and the OTLP sink.
	_ "google.golang.org/grpc"
	_ "google.golang.org/grpc/codes"
	_ "google.golang.org/grpc/credentials"
	_ "google.golang.org/grpc/credentials/insecure"
	_ "google.golang.org/grpc/encoding/gzip"
	_ "google.golang.org/grpc/health"
	_ "google.golang.org/grpc/health/grpc_health_v1"
	_ "google.golang.org/grpc/metadata"
	_ "google.golang.org/grpc/status"
	_ "google.golang.org/protobuf/encoding/protojson"
	_ "google.golang.org/protobuf/proto"
	_ "google.golang.org/protobuf/reflect/protoreflect"
	_ "google.golang.org/protobuf/runtime/protoimpl"
	_ "google.golang.org/protobuf/types/known/emptypb"
	_ "google.golang.org/protobuf/types/known/timestamppb"
)
