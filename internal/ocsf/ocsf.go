// Package ocsf maps the network decision records and the events of the
// daemon to records of the Open Cybersecurity Schema Framework (OCSF),
// version 1.10.0. SIEM tools read OCSF records.
//
// FromAudit maps a record of the policy log (audit.Record). FromEvent maps
// an event of the event bus (events.Event). Each record is one JSON object
// (encoding/json), so a caller can write one record on each line.
//
// # Classes
//
//   - network.decision and the policy log: 4001 Network Activity
//     (forward, transparent, tcp, mirror and host-port records), 4002 HTTP
//     Activity (a record with an HTTP method, and every MCP record), 4003
//     DNS Activity (dns records), and 2004 Detection Finding
//     (credential-misuse records).
//   - alert: 2004 Detection Finding.
//   - token: 3002 Authentication.
//   - approval.requested, approval.resolved and org.policy: 3004 Entity
//     Management.
//   - sandbox.state: 6002 Application Lifecycle.
//   - every other event type that a sink can get: 0 Base Event.
//
// An event of a type that this package does not know gives no record.
//
// # Safe output
//
// The package reads the data of an event from its JSON form into structs
// of this package. So only the fields that this package names go into a
// record: never a secret value, a token, a code, a header value, a body or
// a full URL with its query. Each text value is cleaned (no control
// characters, no bidi controls, no bad UTF-8) and cut to a length limit,
// because the data of a sandbox is untrusted.
//
// Records use the profiles host (device) and security_control (action_id,
// disposition_id, firewall_rule, policy). metadata.profiles names the
// profiles of each record.
package ocsf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Version is the version of the OCSF schema of the records.
const Version = "1.10.0"

// Product is the product name and vendor name of the records
// (metadata.product).
const Product = "Sandpit"

// Class UIDs.
const (
	ClassBaseEvent            = 0
	ClassDetectionFinding     = 2004
	ClassAuthentication       = 3002
	ClassEntityManagement     = 3004
	ClassNetworkActivity      = 4001
	ClassHTTPActivity         = 4002
	ClassDNSActivity          = 4003
	ClassApplicationLifecycle = 6002
)

// Log names (metadata.log_name).
const (
	// LogPolicy is the log name of the records of FromAudit: the policy
	// log of GET /v1/policy/log.
	LogPolicy = "policy-log"
	// LogEvents is the log name of the records of FromEvent: the event
	// stream of GET /v1/events.
	LogEvents = "events"
)

// Profiles (metadata.profiles).
const (
	ProfileHost            = "host"
	ProfileSecurityControl = "security_control"
)

// Meta holds the facts about the daemon that each record needs. The
// caller gives it, because this package does not read the host.
type Meta struct {
	// Hostname is the name of the host of the daemon (device.hostname).
	// A record has no device when it is empty.
	Hostname string
	// Version is the version of Sandpit (metadata.product.version).
	Version string
	// User is the name of the user that runs the daemon. It is the actor
	// of approval records (actor.user.name).
	User string
	// OrgPolicy is the name of the organisation policy bundle that the
	// daemon applies, and OrgSerial is its serial number. A record of a
	// rule of the organisation policy names them in policy. Empty when
	// there is no active bundle.
	OrgPolicy string
	OrgSerial int64
}

// Record is one OCSF record. Marshal it with encoding/json. The fields are
// the attributes of the classes of this package. A field that a class does
// not use stays empty and is left out of the JSON.
type Record struct {
	ClassUID      int    `json:"class_uid"`
	ClassName     string `json:"class_name"`
	CategoryUID   int    `json:"category_uid"`
	CategoryName  string `json:"category_name"`
	ActivityID    int    `json:"activity_id"`
	ActivityName  string `json:"activity_name"`
	TypeUID       int64  `json:"type_uid"`
	TypeName      string `json:"type_name"`
	Time          int64  `json:"time"`
	Count         int    `json:"count,omitempty"`
	StartTime     int64  `json:"start_time,omitempty"`
	EndTime       int64  `json:"end_time,omitempty"`
	SeverityID    int    `json:"severity_id"`
	Severity      string `json:"severity"`
	Message       string `json:"message,omitempty"`
	StatusID      int    `json:"status_id,omitempty"`
	Status        string `json:"status,omitempty"`
	StatusCode    string `json:"status_code,omitempty"`
	StatusDetail  string `json:"status_detail,omitempty"`
	ActionID      int    `json:"action_id,omitempty"`
	Action        string `json:"action,omitempty"`
	DispositionID int    `json:"disposition_id,omitempty"`
	Disposition   string `json:"disposition,omitempty"`
	IsAlert       bool   `json:"is_alert,omitempty"`

	Metadata Metadata `json:"metadata"`
	Device   *Device  `json:"device,omitempty"`
	Actor    *Actor   `json:"actor,omitempty"`

	SrcEndpoint    *Endpoint       `json:"src_endpoint,omitempty"`
	DstEndpoint    *Endpoint       `json:"dst_endpoint,omitempty"`
	ConnectionInfo *ConnectionInfo `json:"connection_info,omitempty"`
	Traffic        *Traffic        `json:"traffic,omitempty"`
	FirewallRule   *FirewallRule   `json:"firewall_rule,omitempty"`
	Policy         *Policy         `json:"policy,omitempty"`

	HTTPRequest  *HTTPRequest  `json:"http_request,omitempty"`
	HTTPResponse *HTTPResponse `json:"http_response,omitempty"`

	Query   *DNSQuery   `json:"query,omitempty"`
	Answers []DNSAnswer `json:"answers,omitempty"`
	RcodeID *int        `json:"rcode_id,omitempty"`
	Rcode   string      `json:"rcode,omitempty"`

	FindingInfo *FindingInfo `json:"finding_info,omitempty"`
	Evidences   []Evidence   `json:"evidences,omitempty"`

	Entity *Entity `json:"entity,omitempty"`

	User           *User    `json:"user,omitempty"`
	Service        *Service `json:"service,omitempty"`
	AuthProtocolID int      `json:"auth_protocol_id,omitempty"`
	AuthProtocol   string   `json:"auth_protocol,omitempty"`
	IsRemote       *bool    `json:"is_remote,omitempty"`

	Application *Application `json:"application,omitempty"`

	Unmapped *Unmapped `json:"unmapped,omitempty"`
}

// Marshal returns the JSON form of a record on one line, with no newline
// at the end. It does not escape the characters <, > and &, so that a
// record stays short.
func Marshal(r Record) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Metadata is the metadata object of a record.
type Metadata struct {
	Version string `json:"version"`
	Product Prod   `json:"product"`
	// LogName is LogPolicy or LogEvents.
	LogName string `json:"log_name,omitempty"`
	// EventCode is the event type of a record of FromEvent.
	EventCode string `json:"event_code,omitempty"`
	// UID and Sequence are the sequence number of the event of a record
	// of FromEvent. A client sends it as Last-Event-ID.
	UID      string `json:"uid,omitempty"`
	Sequence int64  `json:"sequence,omitempty"`
	// OriginalTime is the time of the record or event in RFC 3339 format
	// with nanoseconds.
	OriginalTime string   `json:"original_time,omitempty"`
	Profiles     []string `json:"profiles,omitempty"`
}

// Prod is a product object.
type Prod struct {
	Name       string `json:"name"`
	VendorName string `json:"vendor_name"`
	Version    string `json:"version,omitempty"`
}

// Device is the host of the daemon.
type Device struct {
	Hostname string `json:"hostname"`
	// TypeID is 0 (Unknown): the daemon does not know the kind of host.
	TypeID int    `json:"type_id"`
	Type   string `json:"type"`
}

// Actor is the actor object of a record.
type Actor struct {
	User *User `json:"user,omitempty"`
}

// User is a user object.
type User struct {
	Name string `json:"name,omitempty"`
	UID  string `json:"uid,omitempty"`
}

// Service is a service object.
type Service struct {
	Name string `json:"name"`
}

// Endpoint is a network endpoint object.
type Endpoint struct {
	Name     string `json:"name,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	IP       string `json:"ip,omitempty"`
	Port     int    `json:"port,omitempty"`
	// TypeID 6 (Virtual) marks a sandbox.
	TypeID int    `json:"type_id,omitempty"`
	Type   string `json:"type,omitempty"`
}

// ConnectionInfo is a network connection information object.
type ConnectionInfo struct {
	ProtocolName string `json:"protocol_name,omitempty"`
	// DirectionID is 2 (Outbound): a sandbox connects out.
	DirectionID int    `json:"direction_id"`
	Direction   string `json:"direction"`
}

// Traffic is a network traffic object.
type Traffic struct {
	Bytes    int64 `json:"bytes"`
	BytesIn  int64 `json:"bytes_in"`
	BytesOut int64 `json:"bytes_out"`
}

// FirewallRule names the rule that made a decision.
type FirewallRule struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
}

// Policy names the policy of the rule that made a decision: "local" for
// the rules of the user and the built-in rules, or the name of the
// organisation policy bundle.
type Policy struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// HTTPRequest is an HTTP request object.
type HTTPRequest struct {
	HTTPMethod string `json:"http_method,omitempty"`
	URL        *URL   `json:"url,omitempty"`
}

// URL is a URL object. It never has a query.
type URL struct {
	Scheme   string `json:"scheme,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Port     int    `json:"port,omitempty"`
	Path     string `json:"path"`
}

// HTTPResponse is an HTTP response object.
type HTTPResponse struct {
	Code int `json:"code"`
}

// DNSQuery is a DNS query object.
type DNSQuery struct {
	Hostname string `json:"hostname"`
}

// DNSAnswer is a DNS answer object.
type DNSAnswer struct {
	Rdata    string `json:"rdata"`
	Type     string `json:"type,omitempty"`
	Hostname string `json:"hostname,omitempty"`
}

// FindingInfo is a finding information object.
type FindingInfo struct {
	UID         string   `json:"uid"`
	Title       string   `json:"title"`
	Desc        string   `json:"desc,omitempty"`
	Types       []string `json:"types,omitempty"`
	CreatedTime int64    `json:"created_time,omitempty"`
}

// Evidence is an evidences object.
type Evidence struct {
	SrcEndpoint *Endpoint `json:"src_endpoint,omitempty"`
	DstEndpoint *Endpoint `json:"dst_endpoint,omitempty"`
}

// Entity is a managed entity object.
type Entity struct {
	UID     string `json:"uid,omitempty"`
	Name    string `json:"name,omitempty"`
	TypeID  int    `json:"type_id"`
	Type    string `json:"type"`
	Version string `json:"version,omitempty"`
}

// Application is an application object: a sandbox.
type Application struct {
	Name string `json:"name,omitempty"`
	UID  string `json:"uid,omitempty"`
	Type string `json:"type"`
}

// Unmapped holds the Sandpit fields that have no OCSF attribute.
type Unmapped struct {
	Sandpit any `json:"sandpit"`
}

// Text limits in bytes. A longer text is cut and ends with "...".
const (
	maxName    = 256  // names, IDs, kinds, states
	maxHost    = 260  // host names
	maxPath    = 2048 // URL paths
	maxText    = 1000 // reasons, messages, errors
	maxDetails = 32   // alert details
	maxRefs    = 16   // kit references of an approval
)

// class describes a class: its name, its category and the captions of the
// activities that this package uses.
type class struct {
	name         string
	category     int
	categoryName string
	activities   map[int]string
}

// activityOther is the activity ID "Other". Its activity_name is the
// label of the source.
const activityOther = 99

var classes = map[int]class{
	ClassBaseEvent:        {"Base Event", 0, "Uncategorized", map[int]string{}},
	ClassDetectionFinding: {"Detection Finding", 2, "Findings", map[int]string{1: "Create"}},
	ClassAuthentication:   {"Authentication", 3, "Identity & Access Management", map[int]string{1: "Logon"}},
	ClassEntityManagement: {"Entity Management", 3, "Identity & Access Management", map[int]string{1: "Create", 3: "Update"}},
	ClassNetworkActivity:  {"Network Activity", 4, "Network Activity", map[int]string{5: "Refuse", 6: "Traffic"}},
	ClassHTTPActivity:     {"HTTP Activity", 4, "Network Activity", httpActivityNames()},
	ClassDNSActivity:      {"DNS Activity", 4, "Network Activity", map[int]string{1: "Query"}},
	ClassApplicationLifecycle: {"Application Lifecycle", 6, "Application Activity",
		map[int]string{1: "Install", 2: "Remove", 3: "Start", 4: "Stop"}},
}

// httpMethods maps an HTTP method to its activity ID and caption in HTTP
// Activity. The method names are the values of http_request.http_method.
var httpMethods = map[string]struct {
	id      int
	caption string
}{
	"CONNECT": {1, "Connect"}, "DELETE": {2, "Delete"}, "GET": {3, "Get"}, "HEAD": {4, "Head"},
	"OPTIONS": {5, "Options"}, "POST": {6, "Post"}, "PUT": {7, "Put"}, "TRACE": {8, "Trace"},
	"PATCH": {9, "Patch"}, "ACL": {10, "ACL"}, "BASELINE-CONTROL": {11, "Baseline Control"},
	"BIND": {12, "Bind"}, "CHECKIN": {13, "Check In"}, "CHECKOUT": {14, "Check Out"},
	"COPY": {15, "Copy"}, "LABEL": {16, "Label"}, "LINK": {17, "Link"}, "LOCK": {18, "Lock"},
	"MERGE": {19, "Merge"}, "MKACTIVITY": {20, "Make Activity"}, "MKCALENDAR": {21, "Make Calendar"},
	"MKCOL": {22, "Make Collection"}, "MKREDIRECTREF": {23, "Make Redirect Reference"},
	"MKWORKSPACE": {24, "Make Workspace"}, "MOVE": {25, "Move"}, "ORDERPATCH": {26, "Order Patch"},
	"PRI": {27, "PRI"}, "PROPFIND": {28, "Property Find"}, "PROPPATCH": {29, "Property Patch"},
	"QUERY": {30, "Query"}, "REBIND": {31, "Rebind"}, "REPORT": {32, "Report"},
	"SEARCH": {33, "Search"}, "UNBIND": {34, "Unbind"}, "UNCHECKOUT": {35, "Un-Check Out"},
	"UNLINK": {36, "Unlink"}, "UNLOCK": {37, "Unlock"}, "UPDATE": {38, "Update"},
	"UPDATEREDIRECTREF": {39, "Update Redirect Reference"}, "VERSION-CONTROL": {40, "Version Control"},
}

func httpActivityNames() map[int]string {
	m := make(map[int]string, len(httpMethods))
	for _, v := range httpMethods {
		m[v.id] = v.caption
	}
	return m
}

// Captions of the enum values that this package uses.
var (
	severityNames    = map[int]string{1: "Informational", 2: "Low", 3: "Medium", 4: "High"}
	statusNames      = map[int]string{1: "Success", 2: "Failure"}
	actionNames      = map[int]string{1: "Allowed", 2: "Denied"}
	dispositionNames = map[int]string{1: "Allowed", 2: "Blocked", 8: "Approved", 25: "Rejected"}
	rcodeNames       = map[int]string{0: "NoError", 3: "NXDomain", 5: "Refused"}
)

// Enum values.
const (
	severityInfo   = 1
	severityLow    = 2
	severityMedium = 3
	severityHigh   = 4

	statusSuccess = 1
	statusFailure = 2
	// findingNew is the status_id "New" of a Detection Finding.
	findingNew = 1

	actionAllowed = 1
	actionDenied  = 2

	dispositionAllowed  = 1
	dispositionBlocked  = 2
	dispositionApproved = 8
	dispositionRejected = 25

	endpointVirtual   = 6
	directionOutbound = 2

	rcodeNoError  = 0
	rcodeNXDomain = 3
	rcodeRefused  = 5

	entityPolicy = 5
)

// source tells where a record comes from: the policy log or an event.
type source struct {
	logName   string
	eventCode string
	seq       int64
}

// newRecord returns a record of a class and an activity, with the common
// attributes: time, metadata, device and an informational severity. For
// activityOther, label is the activity_name.
func newRecord(classUID, activity int, label string, t time.Time, m Meta, src source) Record {
	c := classes[classUID]
	name := c.activities[activity]
	if activity == activityOther || name == "" {
		activity, name = activityOther, label
		if name == "" {
			name = "Other"
		}
	}
	r := Record{
		ClassUID:     classUID,
		ClassName:    c.name,
		CategoryUID:  c.category,
		CategoryName: c.categoryName,
		ActivityID:   activity,
		ActivityName: name,
		TypeUID:      int64(classUID)*100 + int64(activity),
		TypeName:     c.name + ": " + name,
		Time:         t.UnixMilli(),
		Metadata: Metadata{
			Version:   Version,
			Product:   Prod{Name: Product, VendorName: Product, Version: cleanText(m.Version, maxName)},
			LogName:   src.logName,
			EventCode: src.eventCode,
		},
	}
	if !t.IsZero() {
		r.Metadata.OriginalTime = t.UTC().Format(time.RFC3339Nano)
	}
	if r.Time < 0 {
		// The OCSF time is in milliseconds since the Unix epoch, so a
		// time before 1970 (also the zero time) has no OCSF time.
		// original_time keeps a time that is not zero as text.
		r.Time = 0
	}
	if src.seq > 0 {
		r.Metadata.UID = strconv.FormatInt(src.seq, 10)
		r.Metadata.Sequence = src.seq
	}
	if h := cleanText(m.Hostname, maxHost); h != "" {
		r.Device = &Device{Hostname: h, Type: "Unknown"}
	}
	r.setSeverity(severityInfo)
	return r
}

func (r *Record) setSeverity(id int) {
	r.SeverityID, r.Severity = id, severityNames[id]
}

func (r *Record) setStatus(id int, detail string) {
	r.StatusID, r.Status = id, statusNames[id]
	r.StatusDetail = cleanText(detail, maxText)
}

// setFindingStatus sets the status "New" of a Detection Finding.
func (r *Record) setFindingStatus(detail string) {
	r.StatusID, r.Status = findingNew, "New"
	r.StatusDetail = cleanText(detail, maxText)
}

func (r *Record) setAction(action, disposition int) {
	r.ActionID, r.Action = action, actionNames[action]
	r.DispositionID, r.Disposition = disposition, dispositionNames[disposition]
}

// finish sets metadata.profiles from the attributes of the record.
func (r *Record) finish() Record {
	var p []string
	if r.Device != nil {
		p = append(p, ProfileHost)
	}
	if r.ActionID != 0 || r.DispositionID != 0 || r.FirewallRule != nil || r.Policy != nil {
		p = append(p, ProfileSecurityControl)
	}
	r.Metadata.Profiles = p
	return *r
}

// sandboxEndpoint returns the endpoint of a sandbox, or nil for no name.
func sandboxEndpoint(name string) *Endpoint {
	name = cleanText(name, maxName)
	if name == "" {
		return nil
	}
	return &Endpoint{Name: name, TypeID: endpointVirtual, Type: "Virtual"}
}

// hostEndpoint returns the endpoint of a destination: a host name, an IP
// address and a port. A host that is an IP address goes into ip. A host
// that is not a DNS name, for example the "stdio:<helper>" target of a
// local MCP server, goes into name. It returns nil when nothing is known.
func hostEndpoint(host, ip string, port int) *Endpoint {
	e := &Endpoint{Port: port}
	host = cleanText(host, maxHost)
	if a, ok := parseIP(host); ok {
		e.IP = a
	} else if isHostname(host) {
		e.Hostname = host
	} else if host != "" {
		e.Name = host
	}
	if a, ok := parseIP(ip); ok {
		e.IP = a
	}
	if e.Hostname == "" && e.IP == "" && e.Name == "" {
		return nil
	}
	return e
}

// parseIP returns the canonical form of an IP address. An IPv4-mapped
// IPv6 address gives the IPv4 form, and a zone is dropped.
func parseIP(s string) (string, bool) {
	if s == "" || len(s) > 64 {
		return "", false
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	return a.Unmap().WithZone("").String(), true
}

// isHostname tells if s looks like a DNS name: labels of letters, digits,
// hyphens and underscores, with dots between them. A trailing dot is
// allowed.
func isHostname(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, c := range label {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '*':
			default:
				return false
			}
		}
	}
	return true
}

// cleanText makes untrusted text safe for a record: it replaces control
// characters, line and paragraph separators, bidi controls and bad UTF-8
// with spaces, cuts the text to at most max bytes and then adds "..." to
// show the cut. It trims spaces at both ends.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == ' ' || r == ' ' ||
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

// digest returns a stable ID from the parts: 32 hex digits of their
// SHA-256 hash.
func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// isOrgRule tells if a rule ID belongs to the organisation policy. An ID
// that the policy gives to a rule starts with "org-". A rule of the policy
// with no ID gets "o-" and 8 hex digits (package policy). The built-in IDs
// (org:invalid, org:not-allowed, org:http-not-allowed, org:hook:<name>)
// start with "org:".
func isOrgRule(id string) bool {
	if strings.HasPrefix(id, "org-") || strings.HasPrefix(id, "org:") {
		return true
	}
	h, ok := strings.CutPrefix(id, "o-")
	if !ok || len(h) != 8 {
		return false
	}
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// policyOf returns the policy object of a rule.
func policyOf(ruleID string, m Meta) *Policy {
	if !isOrgRule(ruleID) {
		return &Policy{Name: "local"}
	}
	p := &Policy{Name: cleanText(m.OrgPolicy, maxName)}
	if p.Name == "" {
		p.Name = "organisation"
	}
	if m.OrgSerial > 0 {
		p.Version = strconv.FormatInt(m.OrgSerial, 10)
	}
	return p
}

// firewallRule returns the firewall rule object of a rule ID, or nil.
func firewallRule(ruleID string) *FirewallRule {
	id := cleanText(ruleID, maxName)
	if id == "" {
		return nil
	}
	return &FirewallRule{UID: id, Name: id}
}
