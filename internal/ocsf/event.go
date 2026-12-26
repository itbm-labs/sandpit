package ocsf

import (
	"bytes"
	"encoding/json"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
)

// maxData is the largest JSON form of the data of an event that FromEvent
// reads. An event with more data gives no record.
const maxData = 1 << 20

// eventTypes are the event types that FromEvent maps: the event types that
// an event sink can get. An event of another type gives no record, because
// this package cannot know that its data is safe to send.
var eventTypes = []string{
	events.TypeSandboxState,
	events.TypeNetworkDecision,
	events.TypeApprovalRequested,
	events.TypeApprovalResolved,
	events.TypeAlert,
	events.TypeOperation,
	events.TypePortState,
	events.TypePortListen,
	events.TypeSSHSignature,
	events.TypeReview,
	events.TypeOAuthBrowser,
	events.TypeOAuthLogin,
	events.TypeOAuthRefresh,
	events.TypeToken,
	events.TypeKitPhase,
	events.TypeSSHSession,
	events.TypeMCPServer,
	events.TypeOrgPolicy,
	events.TypeDisplayConnected,
	events.TypeDisplayDisconnected,
	events.TypeAgentState,
	events.TypeNotification,
}

// EventTypes returns the event types that FromEvent maps, in a fixed
// order.
func EventTypes() []string { return slices.Clone(eventTypes) }

// KnownType tells if FromEvent maps events of type t.
func KnownType(t string) bool { return slices.Contains(eventTypes, t) }

// FromEvent maps an event of the event bus to an OCSF record. ok is false
// for an event type that this package does not know, and for data that
// does not fit the event type.
//
//   - network.decision: as FromAudit;
//   - alert: 2004 Detection Finding;
//   - token: 3002 Authentication;
//   - approval.requested, approval.resolved and org.policy: 3004 Entity
//     Management;
//   - sandbox.state: 6002 Application Lifecycle;
//   - the other known types: 0 Base Event, with the known fields of the
//     data under unmapped.sandpit.
//
// metadata.sequence and metadata.uid hold the sequence number of the
// event, and metadata.event_code holds its type.
func FromEvent(e events.Event, m Meta) (Record, bool) {
	if !KnownType(e.Type) {
		return Record{}, false
	}
	raw, err := json.Marshal(e.Data)
	if err != nil || len(raw) > maxData {
		return Record{}, false
	}
	src := source{logName: LogEvents, eventCode: e.Type, seq: e.Seq}
	var rec Record
	var ok bool
	switch e.Type {
	case events.TypeNetworkDecision:
		rec, ok = decisionEvent(raw, e, m, src)
	case events.TypeAlert:
		rec, ok = alertEvent(raw, e, m, src)
	case events.TypeApprovalRequested, events.TypeApprovalResolved:
		rec, ok = approvalEvent(raw, e, m, src)
	case events.TypeToken:
		rec, ok = tokenEvent(raw, e, m, src)
	case events.TypeOrgPolicy:
		rec, ok = orgPolicyEvent(raw, e, m, src)
	case events.TypeSandboxState:
		rec, ok = sandboxStateEvent(raw, e, m, src)
	default:
		rec, ok = baseEvent(raw, e, m, src)
	}
	if !ok {
		return Record{}, false
	}
	return rec.finish(), true
}

// decode reads the JSON form of event data into v. Data that is not a
// JSON object gives false.
func decode(raw []byte, v any) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	return json.Unmarshal(raw, v) == nil
}

func decisionEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	var r audit.Record
	if !decode(raw, &r) || (r.Decision != "allow" && r.Decision != "deny") {
		return Record{}, false
	}
	if r.Time.IsZero() {
		r.Time = e.Time
	}
	if r.Sandbox == "" {
		r.Sandbox = e.Sandbox
	}
	return fromAudit(r, m, src), true
}

// alertData is the data of an alert event.
type alertData struct {
	Kind    string            `json:"kind"`
	Message string            `json:"message"`
	Details map[string]string `json:"details"`
}

// alertExtra holds the fields of an alert that have no OCSF attribute.
type alertExtra struct {
	Kind    string            `json:"kind"`
	Sandbox string            `json:"sandbox,omitempty"`
	Details map[string]string `json:"details,omitempty"`
}

// Alert severities. The kinds that this map does not name have a low
// severity.
var alertSeverity = map[string]int{
	events.AlertCredentialMisuse: severityHigh,
	events.AlertOrgPolicy:        severityHigh,
	events.AlertGitHookRestored:  severityMedium,
	events.AlertGitConfig:        severityMedium,
	events.AlertHostFile:         severityMedium,
	events.AlertDiskLimit:        severityMedium,
	events.AlertMemoryLimit:      severityMedium,
	events.AlertHostDisk:         severityMedium,
}

// alertTitles are the finding titles of the alert kinds. Another kind
// gets a title from its name.
var alertTitles = map[string]string{
	events.AlertCredentialMisuse: "Credential misuse",
	events.AlertGitHookRestored:  "Git hook restored",
	events.AlertGitConfig:        "Git configuration",
	events.AlertHostFile:         "Workspace file that runs on the host",
	events.AlertHardLink:         "Hard link in the workspace",
	events.AlertNetworkFolder:    "Network folder",
	events.AlertDiskLimit:        "Disk limit",
	events.AlertDiskUsage:        "Disk use near the limit",
	events.AlertHostDisk:         "Little disk space on the host",
	events.AlertMemoryUsage:      "Memory use near the limit",
	events.AlertMemoryLimit:      "Memory limit",
	events.AlertOAuthNeedsLogin:  "OAuth login needed",
	events.AlertOrgPolicy:        "Organisation policy",
	events.AlertEventSink:        "Event sink failure",
	events.AlertCredentialHelper: "Credential helper failure",
	events.AlertDriverPlugin:     "Driver plug-in failure",
	events.AlertAuthBlocked:      "Authentication blocked",
	events.AlertCredentialRate:   "Credential rate limit",
	events.AlertUsageBudget:      "Usage budget",

	events.AlertCredentialRejected: "Credential refused by a server",
	events.AlertOwnCredential:      "Credential that is not from the gateway",
}

// Limits of the details of an alert.
const (
	maxDetailKey   = 64
	maxDetailValue = 256
)

func alertEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	var a alertData
	if !decode(raw, &a) {
		return Record{}, false
	}
	kind := cleanText(a.Kind, maxName)
	if kind == "" {
		return Record{}, false
	}
	rec := newRecord(ClassDetectionFinding, 1, "", e.Time, m, src)
	sev, ok := alertSeverity[kind]
	if !ok {
		sev = severityLow
	}
	rec.setSeverity(sev)
	rec.setFindingStatus("")
	rec.IsAlert = true
	msg := cleanText(a.Message, maxText)
	rec.Message = msg
	uid := rec.Metadata.UID
	if uid == "" {
		uid = digest("alert", e.Time.UTC().String(), e.Sandbox, kind, a.Message)
	}
	title := alertTitles[kind]
	if title == "" {
		title = titleOf(kind)
	}
	rec.FindingInfo = &FindingInfo{UID: uid, Title: title, Desc: msg, Types: []string{kind}, CreatedTime: rec.Time}
	sandbox := cleanText(e.Sandbox, maxName)
	if ep := sandboxEndpoint(sandbox); ep != nil {
		rec.Evidences = []Evidence{{SrcEndpoint: ep}}
	}
	rec.Unmapped = &Unmapped{Sandpit: alertExtra{Kind: kind, Sandbox: sandbox, Details: cleanDetails(a.Details)}}
	return rec, true
}

// cleanDetails returns the details of an alert, cleaned: at most
// maxDetails entries (the first keys in sorted order), with short keys and
// values.
func cleanDetails(d map[string]string) map[string]string {
	if len(d) == 0 {
		return nil
	}
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make(map[string]string, min(len(keys), maxDetails))
	for _, k := range keys {
		if len(out) == maxDetails {
			break
		}
		ck := cleanText(k, maxDetailKey)
		if ck == "" {
			continue
		}
		if _, dup := out[ck]; dup {
			continue
		}
		out[ck] = cleanText(d[k], maxDetailValue)
	}
	return out
}

// titleOf makes a title from a kind name: "disk-limit" gives "Disk
// limit".
func titleOf(kind string) string {
	s := strings.ReplaceAll(kind, "-", " ")
	if s != "" && s[0] >= 'a' && s[0] <= 'z' {
		s = string(s[0]-'a'+'A') + s[1:]
	}
	return s
}

// approvalData is the data of an approval event: the fields of an
// approvals.Pending that a record can show. It has no browser URL and no
// command line of a process, because they can hold a secret.
type approvalData struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Sandbox  string `json:"sandbox"`
	Host     string `json:"host"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	PathType string `json:"path_type"`
	SSH      *struct {
		KeyFingerprint string `json:"key_fingerprint"`
		KeyType        string `json:"key_type"`
		Purpose        string `json:"purpose"`
		Namespace      string `json:"namespace"`
	} `json:"ssh"`
	Browser *struct {
		Host  string `json:"host"`
		Path  string `json:"path"`
		Login bool   `json:"login"`
	} `json:"browser"`
	Kit *struct {
		Identity    string   `json:"identity"`
		DisplayName string   `json:"display_name"`
		Refs        []string `json:"refs"`
	} `json:"kit"`
	Warning string `json:"warning"`
	State   string `json:"state"`
}

// approvalExtra holds the fields of an approval that have no OCSF
// attribute.
type approvalExtra struct {
	Kind      string   `json:"kind"`
	State     string   `json:"state"`
	Host      string   `json:"host,omitempty"`
	IP        string   `json:"ip,omitempty"`
	Port      int      `json:"port,omitempty"`
	PathType  string   `json:"path_type,omitempty"`
	Purpose   string   `json:"purpose,omitempty"`
	Namespace string   `json:"namespace,omitempty"`
	KeyType   string   `json:"key_type,omitempty"`
	Login     bool     `json:"login,omitempty"`
	KitName   string   `json:"kit_name,omitempty"`
	KitRefs   []string `json:"kit_refs,omitempty"`
	Warning   string   `json:"warning,omitempty"`
}

// Approval states (approvals.State*).
const (
	approvalAllowed = "allowed"
	approvalDenied  = "denied"
	approvalExpired = "expired"
)

func approvalEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	var p approvalData
	if !decode(raw, &p) {
		return Record{}, false
	}
	id := cleanText(p.ID, maxName)
	if id == "" {
		return Record{}, false
	}
	activity := 1 // Create
	if e.Type == events.TypeApprovalResolved {
		activity = 3 // Update
	}
	rec := newRecord(ClassEntityManagement, activity, "", e.Time, m, src)
	x := approvalExtra{
		Kind:     cleanText(p.Kind, maxName),
		State:    cleanText(p.State, maxName),
		PathType: cleanText(p.PathType, maxName),
		Warning:  cleanText(p.Warning, maxText),
	}
	var name string
	switch {
	case p.SSH != nil:
		name = cleanText(p.SSH.KeyFingerprint, maxName)
		x.Purpose = cleanText(p.SSH.Purpose, maxName)
		x.Namespace = cleanText(p.SSH.Namespace, maxName)
		x.KeyType = cleanText(p.SSH.KeyType, maxName)
	case p.Kit != nil:
		name = cleanText(p.Kit.Identity, maxName)
		x.KitName = cleanText(p.Kit.DisplayName, maxName)
		for _, ref := range p.Kit.Refs {
			if len(x.KitRefs) == maxRefs {
				break
			}
			if ref = cleanText(ref, maxName); ref != "" {
				x.KitRefs = append(x.KitRefs, ref)
			}
		}
	case p.Browser != nil:
		path := p.Browser.Path
		if i := strings.IndexAny(path, "?#"); i >= 0 {
			path = path[:i]
		}
		name = cleanText(cleanText(p.Browser.Host, maxHost)+path, maxPath)
		x.Login = p.Browser.Login
	}
	host := cleanText(p.Host, maxHost)
	if p.Port > 0 && p.Port <= 65535 {
		x.Port = p.Port
	}
	x.Host = host
	if ip, ok := parseIP(p.IP); ok {
		x.IP = ip
	}
	if name == "" && host != "" {
		name = host
		if x.Port > 0 {
			name = net.JoinHostPort(host, strconv.Itoa(x.Port))
		}
	}
	rec.Entity = &Entity{UID: id, Name: name, TypeID: activityOther, Type: "Approval"}
	if e.Type == events.TypeApprovalResolved {
		switch p.State {
		case approvalAllowed:
			rec.setAction(actionAllowed, dispositionApproved)
			rec.Actor = daemonUser(m)
		case approvalDenied:
			rec.setAction(actionDenied, dispositionRejected)
			rec.Actor = daemonUser(m)
		case approvalExpired:
			rec.setAction(actionDenied, dispositionRejected)
			rec.StatusDetail = "The approval expired."
		}
	}
	rec.SrcEndpoint = sandboxEndpoint(firstNonEmpty(p.Sandbox, e.Sandbox))
	rec.Unmapped = &Unmapped{Sandpit: x}
	return rec, true
}

// daemonUser returns the actor of an answer: the user of the daemon, or
// nil when it is not known.
func daemonUser(m Meta) *Actor {
	name := cleanText(m.User, maxName)
	if name == "" {
		return nil
	}
	return &Actor{User: &User{Name: name}}
}

func boolPtr(b bool) *bool { return &b }

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// tokenData is the data of a token event. It never holds the value of a
// token.
type tokenData struct {
	Action    string `json:"action"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	Transport string `json:"transport"`
}

type tokenExtra struct {
	Action    string `json:"action"`
	Scope     string `json:"scope,omitempty"`
	Transport string `json:"transport,omitempty"`
}

func tokenEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	var t tokenData
	if !decode(raw, &t) {
		return Record{}, false
	}
	action := cleanText(t.Action, maxName)
	if action == "" {
		return Record{}, false
	}
	var rec Record
	switch action {
	case events.TokenRefused:
		rec = newRecord(ClassAuthentication, 1, "", e.Time, m, src) // Logon
		rec.setStatus(statusFailure, "The daemon refused the API token.")
		rec.setAction(actionDenied, dispositionBlocked)
		rec.setSeverity(severityLow)
	case events.TokenCreated:
		rec = newRecord(ClassAuthentication, activityOther, "Create Token", e.Time, m, src)
		rec.setStatus(statusSuccess, "")
	case events.TokenRevoked:
		rec = newRecord(ClassAuthentication, activityOther, "Revoke Token", e.Time, m, src)
		rec.setStatus(statusSuccess, "")
	default:
		rec = newRecord(ClassAuthentication, activityOther, action, e.Time, m, src)
	}
	u := &User{Name: cleanText(t.Name, maxName), UID: cleanText(t.ID, maxName)}
	if u.Name == "" && u.UID == "" {
		u.Name = "unknown"
	}
	rec.User = u
	rec.Service = &Service{Name: "sandpitd"}
	rec.AuthProtocolID, rec.AuthProtocol = activityOther, "Bearer token"
	switch t.Transport {
	case events.TokenTransportLocal:
		rec.IsRemote = boolPtr(false)
	case events.TokenTransportSSH, events.TokenTransportTLS, events.TokenTransportHTTP:
		rec.IsRemote = boolPtr(true)
	}
	rec.Unmapped = &Unmapped{Sandpit: tokenExtra{
		Action:    action,
		Scope:     cleanText(t.Scope, maxName),
		Transport: cleanText(t.Transport, maxName),
	}}
	return rec, true
}

// orgPolicyData is the data of an org.policy event.
type orgPolicyData struct {
	State  string `json:"state"`
	Name   string `json:"name"`
	Serial int64  `json:"serial"`
	Error  string `json:"error"`
}

type stateExtra struct {
	State string `json:"state"`
}

func orgPolicyEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	var o orgPolicyData
	if !decode(raw, &o) {
		return Record{}, false
	}
	state := cleanText(o.State, maxName)
	if state == "" {
		return Record{}, false
	}
	rec := newRecord(ClassEntityManagement, 3, "", e.Time, m, src) // Update
	ent := &Entity{Name: cleanText(o.Name, maxName), TypeID: entityPolicy, Type: "Policy"}
	if ent.Name == "" {
		ent.Name = "organisation"
	}
	if o.Serial > 0 {
		ent.Version = strconv.FormatInt(o.Serial, 10)
	}
	rec.Entity = ent
	switch state {
	case events.OrgPolicyActive, events.OrgPolicyNone:
		rec.setStatus(statusSuccess, o.Error)
	default:
		rec.setStatus(statusFailure, o.Error)
		rec.setSeverity(severityMedium)
	}
	rec.Unmapped = &Unmapped{Sandpit: stateExtra{State: state}}
	return rec, true
}

// sandboxStateData is the data of a sandbox.state event.
type sandboxStateData struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	Error string `json:"error"`
}

// sandboxActivities map the states of a sandbox to the activities of
// Application Lifecycle. The other states map to Other.
var sandboxActivities = map[string]int{
	"creating": 1, // Install
	"removed":  2, // Remove
	"running":  3, // Start
	"stopped":  4, // Stop
}

func sandboxStateEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	var s sandboxStateData
	if !decode(raw, &s) {
		return Record{}, false
	}
	state := cleanText(s.State, maxName)
	app := &Application{Name: cleanText(firstNonEmpty(s.Name, e.Sandbox), maxName), UID: cleanText(s.ID, maxName), Type: "Sandbox"}
	if state == "" || (app.Name == "" && app.UID == "") {
		return Record{}, false
	}
	var rec Record
	if id, ok := sandboxActivities[state]; ok {
		rec = newRecord(ClassApplicationLifecycle, id, "", e.Time, m, src)
	} else {
		rec = newRecord(ClassApplicationLifecycle, activityOther, titleOf(state), e.Time, m, src)
	}
	// A state with an error, for example a sandbox that stopped because
	// of an error or a removed sandbox whose create failed, is a failure.
	switch {
	case state == "error" || s.Error != "":
		rec.setStatus(statusFailure, s.Error)
		rec.setSeverity(severityMedium)
	case rec.ActivityID != activityOther:
		rec.setStatus(statusSuccess, "")
	}
	rec.Application = app
	rec.Unmapped = &Unmapped{Sandpit: stateExtra{State: state}}
	return rec, true
}
