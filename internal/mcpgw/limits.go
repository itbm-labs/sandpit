package mcpgw

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Limits of the broker. An MCP server is untrusted, so the broker checks
// each item that a server lists before it shows the item to a guest.
const (
	// MaxToolsPerServer is the largest number of tools that the broker
	// takes from one server. The same limit applies to the prompts, the
	// resources and the resource templates of a server.
	MaxToolsPerServer = 512
	// MaxToolsPerSandbox is the largest number of tools that the broker
	// shows to one sandbox. The same limit applies to the prompts, the
	// resources and the resource templates.
	MaxToolsPerSandbox = 2048
	// MaxNameLength is the longest tool or prompt name, with the
	// tool_prefix of the server.
	MaxNameLength = 128
	// MaxSchemaSize is the largest input or output schema of a tool, in
	// bytes of JSON.
	MaxSchemaSize = 64 << 10
	// MaxDescriptionSize is the largest description of a tool, a prompt,
	// a resource or a resource template, in bytes.
	MaxDescriptionSize = 8 << 10
	// MaxTitleSize is the largest title, and the largest name of a
	// resource, in bytes.
	MaxTitleSize = 1 << 10
	// MaxURISize is the largest resource URI or URI template, in bytes.
	MaxURISize = 4 << 10
	// MaxPromptArguments is the largest number of arguments of a prompt.
	MaxPromptArguments = 64
	// MaxServerListBytes is the largest size of the tools of one server,
	// in bytes. The same limit applies to each other kind of list.
	MaxServerListBytes = 8 << 20
	// MaxSandboxListBytes is the largest size of the tools that the
	// broker shows to one sandbox, in bytes. The same limit applies to
	// each other kind of list.
	MaxSandboxListBytes = 16 << 20
	// MaxConcurrentCalls is the largest number of requests of one sandbox
	// that the broker sends to servers at the same time. The broker
	// refuses more requests with CodeBusy.
	MaxConcurrentCalls = 32
	// MaxRequestBody is the largest HTTP request body from a guest.
	MaxRequestBody = 4 << 20
)

// JSON-RPC error codes of the broker. The codes from -32000 to -32099 are
// for the server in JSON-RPC 2.0.
const (
	// CodeBusy is the error when a sandbox has MaxConcurrentCalls
	// requests in progress.
	CodeBusy = -32000
	// CodeUnavailable is the error when the broker cannot reach a server,
	// or when a server does not answer in time.
	CodeUnavailable = -32001
	// CodeInputRequired is the error when a server asks the client for
	// input. The broker does not pass these requests to the guest.
	CodeInputRequired = -32002
)

// Internal limits.
const (
	// maxListPages is the largest number of pages that the broker reads
	// from a server for one list.
	maxListPages = 32
	// pageSize and pageBytes limit one page of a list to the guest.
	pageSize  = 128
	pageBytes = 2 << 20
	// maxCursor is the longest cursor from a guest.
	maxCursor = 64
	// maxErrorText is the longest error message that the broker passes
	// to a guest or puts in the status.
	maxErrorText = 1 << 10
	// maxProgressText is the longest message of a progress
	// notification.
	maxProgressText = 1 << 10
	// maxMIMEType is the longest MIME type of an item.
	maxMIMEType = 255
	// itemOverhead is the size that the broker adds to each item for
	// its JSON keys.
	itemOverhead = 64
)

// kind is a kind of list of an MCP server.
type kind int

// Kinds of lists.
const (
	kindTools kind = iota
	kindPrompts
	kindResources
	kindTemplates
	numKinds
)

// method returns the MCP method that lists the kind.
func (k kind) method() string {
	switch k {
	case kindTools:
		return "tools/list"
	case kindPrompts:
		return "prompts/list"
	case kindResources:
		return "resources/list"
	default:
		return "resources/templates/list"
	}
}

// plural returns the name of the items of the kind, for messages.
func (k kind) plural() string {
	switch k {
	case kindTools:
		return "tools"
	case kindPrompts:
		return "prompts"
	case kindResources:
		return "resources"
	default:
		return "resource templates"
	}
}

// item is one entry of a list of a server after the checks: a tool, a
// prompt, a resource or a resource template. The broker made the value
// again with only the fields of the MCP specification.
type item struct {
	// key is the tool or prompt name of the server, the URI of a
	// resource or the URI template of a resource template.
	key string
	// size is about the number of bytes of the item in a list result.
	size int
	// allowed is false for a tool that the tool filter of the server
	// blocks. A blocked tool keeps only its name and description.
	allowed bool

	tool     *mcp.Tool
	prompt   *mcp.Prompt
	resource *mcp.Resource
	template *mcp.ResourceTemplate
}

// listing is a list of one kind from one server, after the checks.
type listing struct {
	kind  kind
	items []item
	// bytes is the sum of the sizes of the allowed items.
	bytes int
	// allowed is the number of allowed items.
	allowed int
	// blocked is the number of blocked tools.
	blocked int
	// full is true when the listing is at a limit, so that the broker
	// reads no more pages.
	full bool
	// morePages is true when the server has more pages than the broker
	// reads.
	morePages bool
	// keys has the key of each item.
	keys map[string]bool
	// drops counts the items that the checks dropped, for each reason.
	drops map[string]int
}

// newListing returns an empty listing of the kind k.
func newListing(k kind) *listing {
	return &listing{kind: k, keys: map[string]bool{}, drops: map[string]int{}}
}

// Reasons to drop an item.
const (
	dropName        = "a name that is not valid"
	dropPrefix      = "a name that is too long with the tool prefix"
	dropSchema      = "a schema that is not valid or too large"
	dropDescription = "a description that is too large"
	dropTitle       = "a title that is too large"
	dropURI         = "a URI that is not valid"
	dropArguments   = "arguments that are not valid"
	dropMIMEType    = "a MIME type that is not valid"
	dropDuplicate   = "a name that the server gives twice"
	dropCount       = "no space in the limit of items"
	dropBytes       = "no space in the size limit"
)

// addTools checks tools from a server and adds them to l. srv gives the
// tool filter and the tool prefix.
func (l *listing) addTools(srv mcpdef.Server, tools []*mcp.Tool) {
	for _, t := range tools {
		if l.full {
			l.drops[dropCount]++
			continue
		}
		if t == nil {
			continue
		}
		it, reason := checkTool(t)
		if reason == "" && !validName(srv.ToolPrefix+it.key) {
			reason = dropPrefix
		}
		if reason != "" {
			l.drops[reason]++
			continue
		}
		it.allowed = srv.ToolAllowed(it.key)
		if !it.allowed {
			// A blocked tool keeps only its name and description: the
			// status shows them, and a call to it gets an audit record.
			it.tool = &mcp.Tool{Name: it.key, Description: it.tool.Description}
			it.size = len(it.key) + len(it.tool.Description) + itemOverhead
		}
		l.add(it)
	}
}

// addPrompts checks prompts from a server and adds them to l.
func (l *listing) addPrompts(prompts []*mcp.Prompt) {
	for _, p := range prompts {
		if l.full {
			l.drops[dropCount]++
			continue
		}
		if p == nil {
			continue
		}
		it, reason := checkPrompt(p)
		if reason != "" {
			l.drops[reason]++
			continue
		}
		it.allowed = true
		l.add(it)
	}
}

// addResources checks resources from a server and adds them to l.
func (l *listing) addResources(resources []*mcp.Resource) {
	for _, r := range resources {
		if l.full {
			l.drops[dropCount]++
			continue
		}
		if r == nil {
			continue
		}
		it, reason := checkResource(r)
		if reason != "" {
			l.drops[reason]++
			continue
		}
		it.allowed = true
		l.add(it)
	}
}

// addTemplates checks resource templates from a server and adds them to
// l.
func (l *listing) addTemplates(templates []*mcp.ResourceTemplate) {
	for _, t := range templates {
		if l.full {
			l.drops[dropCount]++
			continue
		}
		if t == nil {
			continue
		}
		it, reason := checkTemplate(t)
		if reason != "" {
			l.drops[reason]++
			continue
		}
		it.allowed = true
		l.add(it)
	}
}

// add adds a checked item to l. It applies the limits of one server.
func (l *listing) add(it item) {
	if l.keys[it.key] {
		l.drops[dropDuplicate]++
		return
	}
	if !it.allowed {
		// Blocked tools have their own limit, so that they cannot take
		// the space of the allowed tools.
		if l.blocked >= MaxToolsPerServer {
			l.drops[dropCount]++
			return
		}
		l.blocked++
		l.keys[it.key] = true
		l.items = append(l.items, it)
		return
	}
	if l.bytes+it.size > MaxServerListBytes {
		l.drops[dropBytes]++
		l.full = true
		return
	}
	l.keys[it.key] = true
	l.items = append(l.items, it)
	l.allowed++
	l.bytes += it.size
	if l.allowed >= MaxToolsPerServer {
		l.full = true
	}
}

// warnings returns a message for each reason that dropped items, in a
// fixed order.
func (l *listing) warnings() []string {
	var out []string
	for _, reason := range []string{dropName, dropPrefix, dropSchema, dropDescription, dropTitle, dropURI,
		dropArguments, dropMIMEType, dropDuplicate, dropCount, dropBytes} {
		if n := l.drops[reason]; n > 0 {
			out = append(out, fmt.Sprintf("The gateway left out %d %s with %s.", n, l.kind.plural(), reason))
		}
	}
	if l.morePages {
		out = append(out, fmt.Sprintf("The gateway read only the first %d pages of the %s of the server.", maxListPages, l.kind.plural()))
	}
	return out
}

// checkTool checks a tool from a server. It returns the tool made again
// with only the fields of the specification, or the reason to drop it.
// The broker leaves out the icons and _meta of the tool.
func checkTool(t *mcp.Tool) (item, string) {
	if !validName(t.Name) {
		return item{}, dropName
	}
	if len(t.Description) > MaxDescriptionSize {
		return item{}, dropDescription
	}
	if len(t.Title) > MaxTitleSize || t.Annotations != nil && len(t.Annotations.Title) > MaxTitleSize {
		return item{}, dropTitle
	}
	in, ok := schemaJSON(t.InputSchema, true)
	if !ok {
		return item{}, dropSchema
	}
	out, ok := schemaJSON(t.OutputSchema, false)
	if !ok {
		return item{}, dropSchema
	}
	nt := &mcp.Tool{
		Name:        t.Name,
		Title:       t.Title,
		Description: t.Description,
		InputSchema: in,
	}
	if out != nil {
		nt.OutputSchema = out
	}
	size := len(t.Name) + len(t.Title) + len(t.Description) + len(in) + len(out) + itemOverhead
	if a := t.Annotations; a != nil {
		nt.Annotations = &mcp.ToolAnnotations{
			Title:           a.Title,
			ReadOnlyHint:    a.ReadOnlyHint,
			DestructiveHint: copyBool(a.DestructiveHint),
			IdempotentHint:  a.IdempotentHint,
			OpenWorldHint:   copyBool(a.OpenWorldHint),
		}
		size += len(a.Title) + itemOverhead
	}
	return item{key: t.Name, size: size, tool: nt}, ""
}

// schemaJSON returns the JSON of a tool schema. A schema must be a JSON
// object of at most MaxSchemaSize bytes. A missing input schema becomes
// {"type":"object"}. A missing output schema gives nil.
func schemaJSON(schema any, input bool) (json.RawMessage, bool) {
	if schema == nil {
		if input {
			return json.RawMessage(`{"type":"object"}`), true
		}
		return nil, true
	}
	data, err := json.Marshal(schema)
	if err != nil || len(data) > MaxSchemaSize {
		return nil, false
	}
	if string(data) == "null" {
		if input {
			return json.RawMessage(`{"type":"object"}`), true
		}
		return nil, true
	}
	if len(data) < 2 || data[0] != '{' {
		return nil, false
	}
	return json.RawMessage(data), true
}

// checkPrompt checks a prompt from a server, as checkTool does for a
// tool.
func checkPrompt(p *mcp.Prompt) (item, string) {
	if !validName(p.Name) {
		return item{}, dropName
	}
	if len(p.Description) > MaxDescriptionSize {
		return item{}, dropDescription
	}
	if len(p.Title) > MaxTitleSize {
		return item{}, dropTitle
	}
	if len(p.Arguments) > MaxPromptArguments {
		return item{}, dropArguments
	}
	np := &mcp.Prompt{Name: p.Name, Title: p.Title, Description: p.Description}
	size := len(p.Name) + len(p.Title) + len(p.Description) + itemOverhead
	seen := map[string]bool{}
	for _, a := range p.Arguments {
		if a == nil || a.Name == "" || len(a.Name) > MaxNameLength || !plainText(a.Name) || seen[a.Name] ||
			len(a.Title) > MaxTitleSize || len(a.Description) > MaxTitleSize {
			return item{}, dropArguments
		}
		seen[a.Name] = true
		np.Arguments = append(np.Arguments, &mcp.PromptArgument{
			Name:        a.Name,
			Title:       a.Title,
			Description: a.Description,
			Required:    a.Required,
		})
		size += len(a.Name) + len(a.Title) + len(a.Description) + itemOverhead
	}
	return item{key: p.Name, size: size, prompt: np}, ""
}

// checkResource checks a resource from a server, as checkTool does for a
// tool.
func checkResource(r *mcp.Resource) (item, string) {
	if !validURI(r.URI) {
		return item{}, dropURI
	}
	if len(r.Name) > MaxTitleSize || len(r.Title) > MaxTitleSize {
		return item{}, dropTitle
	}
	if len(r.Description) > MaxDescriptionSize {
		return item{}, dropDescription
	}
	if !validMIMEType(r.MIMEType) {
		return item{}, dropMIMEType
	}
	size := r.Size
	if size < 0 {
		size = 0
	}
	nr := &mcp.Resource{
		URI:         r.URI,
		Name:        r.Name,
		Title:       r.Title,
		Description: r.Description,
		MIMEType:    r.MIMEType,
		Size:        size,
		Annotations: copyAnnotations(r.Annotations),
	}
	n := len(r.URI) + len(r.Name) + len(r.Title) + len(r.Description) + len(r.MIMEType) + 2*itemOverhead
	return item{key: r.URI, size: n, resource: nr}, ""
}

// checkTemplate checks a resource template from a server, as checkTool
// does for a tool.
func checkTemplate(t *mcp.ResourceTemplate) (item, string) {
	if !validURI(t.URITemplate) {
		return item{}, dropURI
	}
	if len(t.Name) > MaxTitleSize || len(t.Title) > MaxTitleSize {
		return item{}, dropTitle
	}
	if len(t.Description) > MaxDescriptionSize {
		return item{}, dropDescription
	}
	if !validMIMEType(t.MIMEType) {
		return item{}, dropMIMEType
	}
	nt := &mcp.ResourceTemplate{
		URITemplate: t.URITemplate,
		Name:        t.Name,
		Title:       t.Title,
		Description: t.Description,
		MIMEType:    t.MIMEType,
		Annotations: copyAnnotations(t.Annotations),
	}
	n := len(t.URITemplate) + len(t.Name) + len(t.Title) + len(t.Description) + len(t.MIMEType) + 2*itemOverhead
	return item{key: t.URITemplate, size: n, template: nt}, ""
}

// validName tells if s is a valid tool or prompt name: 1 to
// MaxNameLength ASCII letters, digits, "_", "." and "-".
func validName(s string) bool {
	if s == "" || len(s) > MaxNameLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '.', c == '-':
		default:
			return false
		}
	}
	return true
}

// validURI tells if s is a valid resource URI or URI template: 1 to
// MaxURISize bytes of valid UTF-8 with no control or space characters,
// and a scheme before a ":".
func validURI(s string) bool {
	if s == "" || len(s) > MaxURISize || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	colon := strings.IndexByte(s, ':')
	if colon < 1 {
		return false
	}
	for i := 0; i < colon; i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return true
}

// validMIMEType tells if s is empty or a plausible MIME type: at most
// maxMIMEType printable ASCII characters with no space.
func validMIMEType(s string) bool {
	if len(s) > maxMIMEType {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// plainText tells if s is valid UTF-8 with no control characters.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// copyBool returns a copy of the value of p, or nil.
func copyBool(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// copyAnnotations returns a copy of the annotations of a resource or a
// content item, with only the known fields.
func copyAnnotations(a *mcp.Annotations) *mcp.Annotations {
	if a == nil {
		return nil
	}
	var roles []mcp.Role
	for _, r := range a.Audience {
		if r == "user" || r == "assistant" {
			roles = append(roles, r)
		}
	}
	na := &mcp.Annotations{Audience: roles}
	if len(a.LastModified) <= 64 && plainText(a.LastModified) {
		na.LastModified = a.LastModified
	}
	if a.HasPriority() && a.Priority >= 0 && a.Priority <= 1 {
		na.SetPriority(a.Priority)
	}
	return na
}

// cleanContent returns a copy of a content item of a result with only
// the fields of the specification. It drops _meta and icons. The result
// is false for a content type that a result cannot have.
func cleanContent(c mcp.Content) (mcp.Content, bool) {
	switch v := c.(type) {
	case *mcp.TextContent:
		return &mcp.TextContent{Text: v.Text, Annotations: copyAnnotations(v.Annotations)}, true
	case *mcp.ImageContent:
		if !validMIMEType(v.MIMEType) {
			return nil, false
		}
		return &mcp.ImageContent{Data: v.Data, MIMEType: v.MIMEType, Annotations: copyAnnotations(v.Annotations)}, true
	case *mcp.AudioContent:
		if !validMIMEType(v.MIMEType) {
			return nil, false
		}
		return &mcp.AudioContent{Data: v.Data, MIMEType: v.MIMEType, Annotations: copyAnnotations(v.Annotations)}, true
	case *mcp.ResourceLink:
		if !validURI(v.URI) || !validMIMEType(v.MIMEType) {
			return nil, false
		}
		var size *int64
		if v.Size != nil && *v.Size >= 0 {
			n := *v.Size
			size = &n
		}
		return &mcp.ResourceLink{
			URI:         v.URI,
			Name:        v.Name,
			Title:       v.Title,
			Description: v.Description,
			MIMEType:    v.MIMEType,
			Size:        size,
			Annotations: copyAnnotations(v.Annotations),
		}, true
	case *mcp.EmbeddedResource:
		rc, ok := cleanResourceContents(v.Resource)
		if !ok {
			return nil, false
		}
		return &mcp.EmbeddedResource{Resource: rc, Annotations: copyAnnotations(v.Annotations)}, true
	}
	return nil, false
}

// cleanResourceContents returns a copy of resource contents with only
// the fields of the specification.
func cleanResourceContents(r *mcp.ResourceContents) (*mcp.ResourceContents, bool) {
	if r == nil || !validURI(r.URI) || !validMIMEType(r.MIMEType) {
		return nil, false
	}
	return &mcp.ResourceContents{URI: r.URI, MIMEType: r.MIMEType, Text: r.Text, Blob: r.Blob}, true
}

// errNeedsInput is the error of the clean functions for a result that asks
// the client for input (a multi round-trip request). The broker gives the
// guest errInputRequired for it. It is not a *jsonrpc.Error, so that an
// error answer of a server with the code CodeInputRequired cannot pass
// as it is.
var errNeedsInput = errors.New("the MCP server asked the client for input")

// errInputRequired returns the error for the guest when a server asks the
// client for input.
func errInputRequired() error {
	return &jsonrpc.Error{Code: CodeInputRequired,
		Message: "The MCP server asked the client for input. The MCP gateway does not pass these requests to the sandbox."}
}

// cleanCallResult returns a copy of a tool result with only the fields
// of the specification. It drops the content items of an unknown type.
func cleanCallResult(r *mcp.CallToolResult) (*mcp.CallToolResult, error) {
	if r == nil {
		return &mcp.CallToolResult{Content: []mcp.Content{}}, nil
	}
	if r.NeedsInput() || len(r.InputRequests) > 0 || r.RequestState != "" {
		return nil, errNeedsInput
	}
	out := &mcp.CallToolResult{Content: []mcp.Content{}, IsError: r.IsError, StructuredContent: r.StructuredContent}
	for _, c := range r.Content {
		if nc, ok := cleanContent(c); ok {
			out.Content = append(out.Content, nc)
		}
	}
	return out, nil
}

// cleanPromptResult returns a copy of a prompt result with only the
// fields of the specification.
func cleanPromptResult(r *mcp.GetPromptResult) (*mcp.GetPromptResult, error) {
	if r == nil {
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{}}, nil
	}
	if r.NeedsInput() || len(r.InputRequests) > 0 || r.RequestState != "" {
		return nil, errNeedsInput
	}
	out := &mcp.GetPromptResult{Description: r.Description, Messages: []*mcp.PromptMessage{}}
	for _, m := range r.Messages {
		if m == nil || m.Role != "user" && m.Role != "assistant" {
			continue
		}
		nc, ok := cleanContent(m.Content)
		if !ok {
			continue
		}
		out.Messages = append(out.Messages, &mcp.PromptMessage{Role: m.Role, Content: nc})
	}
	return out, nil
}

// cleanReadResult returns a copy of a resource result with only the
// fields of the specification.
func cleanReadResult(r *mcp.ReadResourceResult) (*mcp.ReadResourceResult, error) {
	if r == nil {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{}}, nil
	}
	if r.NeedsInput() || len(r.InputRequests) > 0 || r.RequestState != "" {
		return nil, errNeedsInput
	}
	out := &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{}}
	for _, c := range r.Contents {
		if nc, ok := cleanResourceContents(c); ok {
			out.Contents = append(out.Contents, nc)
		}
	}
	return out, nil
}

// cleanText makes untrusted text safe for a log line, an error or the
// status: it replaces control, bidirectional and line separator
// characters and bytes that are not UTF-8 with spaces, and cuts the text
// to about max bytes.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
