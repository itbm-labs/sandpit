package mcpgw

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The aggregation of the lists of the servers of a sandbox.
//
// The route /mcp shows the items of all servers of the sandbox. The route
// /mcp/<server> shows the items of one server. The name of a tool that
// the guest sees is the tool_prefix of its server and its name on the
// server. When two servers of the /mcp route give the same name, each of
// these tools gets the name "<server>__<name>" instead, where <name> has
// the prefix. Prompts follow the same rule, with no prefix. Two servers
// that list the same resource URI or URI template are not renamed: the
// first server in the order of the names keeps it.

// collisionSep separates the server name and the tool name when two
// servers of a sandbox give the same tool name.
const collisionSep = "__"

// target is the server and the key of the item that a guest name points
// to.
type target struct {
	// server is the name of the server.
	server string
	// key is the tool or prompt name of the server, or the URI or URI
	// template.
	key string
}

// viewItem is one item that a route shows to a guest.
type viewItem struct {
	// name is the name that the guest sees, or the URI or URI template.
	name   string
	target target
	size   int
	// value is the item to send, with the name that the guest sees.
	value any
}

// serverListing is the listing of one server for a view.
type serverListing struct {
	def mcpdef.Server
	l   *listing
}

// view is the list of one kind that a route shows to a guest.
type view struct {
	kind  kind
	items []viewItem
	// index maps a name of items to its position.
	index map[string]int
	// blocked maps the names of the tools that the tool filter blocks to
	// their server and name. A name in index is never in blocked.
	blocked map[string]target
	// warnings tell about items that the view left out.
	warnings []string
}

// buildView makes the view of the kind k from the listings of the
// servers of a route. The listings must be in the order of the server
// names. aggregate is true for the /mcp route, where names of different
// servers can collide.
func buildView(k kind, servers []serverListing, aggregate bool) *view {
	v := &view{kind: k, index: map[string]int{}, blocked: map[string]target{}}
	names := func(s serverListing, it item) string {
		if k == kindTools {
			return s.def.ToolPrefix + it.key
		}
		return it.key
	}
	// Count the names of the allowed items, so that colliding names get
	// the server name. Resources and templates keep their URIs.
	count := map[string]int{}
	if aggregate && (k == kindTools || k == kindPrompts) {
		for _, s := range servers {
			for _, it := range s.l.items {
				if it.allowed {
					count[names(s, it)]++
				}
			}
		}
	}
	var bytes, renameDrops, dupDrops, countDrops, byteDrops int
	for _, s := range servers {
		for _, it := range s.l.items {
			if !it.allowed {
				continue
			}
			name := names(s, it)
			if count[name] > 1 {
				name = s.def.Name + collisionSep + name
				if !validName(name) {
					renameDrops++
					continue
				}
			}
			if _, dup := v.index[name]; dup {
				dupDrops++
				continue
			}
			if len(v.items) >= MaxToolsPerSandbox {
				countDrops++
				continue
			}
			if bytes+it.size > MaxSandboxListBytes {
				byteDrops++
				continue
			}
			bytes += it.size
			v.index[name] = len(v.items)
			v.items = append(v.items, viewItem{
				name:   name,
				target: target{server: s.def.Name, key: it.key},
				size:   it.size,
				value:  guestValue(it, name),
			})
		}
	}
	if k == kindTools {
		// A call to a blocked tool must get its own error and an audit
		// record. The guest can use the plain name or the long name.
		for _, s := range servers {
			for _, it := range s.l.items {
				if it.allowed {
					continue
				}
				name := names(s, it)
				t := target{server: s.def.Name, key: it.key}
				for _, n := range []string{name, s.def.Name + collisionSep + name} {
					if _, ok := v.index[n]; ok {
						continue
					}
					if _, ok := v.blocked[n]; !ok {
						v.blocked[n] = t
					}
				}
			}
		}
	}
	p := k.plural()
	if renameDrops > 0 {
		v.warnings = append(v.warnings, fmt.Sprintf("The gateway left out %d %s with a name that two servers give, because the name with the server name is too long.", renameDrops, p))
	}
	if dupDrops > 0 {
		v.warnings = append(v.warnings, fmt.Sprintf("The gateway left out %d %s with a name or URI that another server gives.", dupDrops, p))
	}
	if countDrops > 0 {
		v.warnings = append(v.warnings, fmt.Sprintf("The gateway left out %d %s, because a sandbox gets at most %d.", countDrops, p, MaxToolsPerSandbox))
	}
	if byteDrops > 0 {
		v.warnings = append(v.warnings, fmt.Sprintf("The gateway left out %d %s, because the %s of a sandbox are at the size limit.", byteDrops, p, p))
	}
	return v
}

// guestValue returns a copy of the value of it with the name that the
// guest sees.
func guestValue(it item, name string) any {
	switch {
	case it.tool != nil:
		t := *it.tool
		t.Name = name
		return &t
	case it.prompt != nil:
		p := *it.prompt
		p.Name = name
		return &p
	case it.resource != nil:
		return it.resource
	case it.template != nil:
		return it.template
	}
	return nil
}

// lookup returns the target of a name that the guest uses, or false.
func (v *view) lookup(name string) (target, bool) {
	if i, ok := v.index[name]; ok {
		return v.items[i].target, true
	}
	return target{}, false
}

// matchTemplate returns the target of the resource template that matches
// uri, or false. The literal part of a template before its first "{"
// must start uri. The longest literal part wins; with two of the same
// length, the first in the view wins.
func (v *view) matchTemplate(uri string) (target, bool) {
	best := -1
	var t target
	for _, it := range v.items {
		prefix, _, _ := strings.Cut(it.name, "{")
		if !strings.HasPrefix(uri, prefix) {
			continue
		}
		if !strings.Contains(it.name, "{") && prefix != uri {
			continue
		}
		if len(prefix) > best {
			best = len(prefix)
			t = it.target
		}
	}
	return t, best >= 0
}

// cursorPrefix starts each cursor of the broker. A cursor holds the
// position of the next item in the view.
const cursorPrefix = "sandpit-1."

// page returns one page of the view from the position in cursor, and the
// cursor of the next page. An empty cursor is the first page. The next
// cursor is empty on the last page. A page has at most pageSize items and
// about pageBytes bytes, and at least one item.
func (v *view) page(cursor string) ([]viewItem, string, bool) {
	start, ok := parseCursor(cursor, len(v.items))
	if !ok {
		return nil, "", false
	}
	end, bytes := start, 0
	for end < len(v.items) && end-start < pageSize {
		if end > start && bytes+v.items[end].size > pageBytes {
			break
		}
		bytes += v.items[end].size
		end++
	}
	next := ""
	if end < len(v.items) {
		next = cursorPrefix + strconv.Itoa(end)
	}
	return v.items[start:end], next, true
}

// parseCursor returns the position in a cursor from a guest. The position
// can be at most n. An empty cursor gives 0.
func parseCursor(cursor string, n int) (int, bool) {
	if cursor == "" {
		return 0, true
	}
	if len(cursor) > maxCursor || !strings.HasPrefix(cursor, cursorPrefix) {
		return 0, false
	}
	digits := cursor[len(cursorPrefix):]
	if digits == "" || len(digits) > 9 || digits[0] == '0' && len(digits) > 1 {
		return 0, false
	}
	pos := 0
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		pos = pos*10 + int(c-'0')
	}
	if pos > n {
		return 0, false
	}
	return pos, true
}

// toolsResult returns a tools/list result of a page.
func toolsResult(items []viewItem, next string) *mcp.ListToolsResult {
	r := &mcp.ListToolsResult{Tools: []*mcp.Tool{}, NextCursor: next}
	r.Cacheable = noCache
	for _, it := range items {
		r.Tools = append(r.Tools, it.value.(*mcp.Tool))
	}
	return r
}

// promptsResult returns a prompts/list result of a page.
func promptsResult(items []viewItem, next string) *mcp.ListPromptsResult {
	r := &mcp.ListPromptsResult{Prompts: []*mcp.Prompt{}, NextCursor: next}
	r.Cacheable = noCache
	for _, it := range items {
		r.Prompts = append(r.Prompts, it.value.(*mcp.Prompt))
	}
	return r
}

// resourcesResult returns a resources/list result of a page.
func resourcesResult(items []viewItem, next string) *mcp.ListResourcesResult {
	r := &mcp.ListResourcesResult{Resources: []*mcp.Resource{}, NextCursor: next}
	r.Cacheable = noCache
	for _, it := range items {
		r.Resources = append(r.Resources, it.value.(*mcp.Resource))
	}
	return r
}

// templatesResult returns a resources/templates/list result of a page.
func templatesResult(items []viewItem, next string) *mcp.ListResourceTemplatesResult {
	r := &mcp.ListResourceTemplatesResult{ResourceTemplates: []*mcp.ResourceTemplate{}, NextCursor: next}
	r.Cacheable = noCache
	for _, it := range items {
		r.ResourceTemplates = append(r.ResourceTemplates, it.value.(*mcp.ResourceTemplate))
	}
	return r
}

// noCache tells a guest client not to keep a list: the lists of a
// sandbox change when the user changes the servers.
var noCache = mcp.Cacheable{TTLMs: 0, CacheScope: "private"}
