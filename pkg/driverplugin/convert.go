package driverplugin

import (
	"math"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

// The conversions between the public types and the protocol messages.
// The plug-in side checks each request (FromProto of a request) and
// limits each reply (ToProto of a reply). The daemon side checks each
// request before it sends it, and checks and cleans each reply.

// specToProto checks s and converts it for the request.
func specToProto(s *Spec) (*driverpb.Spec, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	p := &driverpb.Spec{
		Id:   s.ID,
		Name: s.Name,
		Image: &driverpb.Image{
			Ref:       s.Image.Ref,
			Digest:    s.Image.Digest,
			RootfsDir: s.Image.RootfsDir,
			Env:       s.Image.Env,
			BaseDisk:  s.Image.BaseDisk,
		},
		Resources: &driverpb.Resources{
			Cpus:        int32(min(s.Resources.CPUs, math.MaxInt32)),
			MemoryBytes: s.Resources.MemoryBytes,
			DiskBytes:   s.Resources.DiskBytes,
		},
		GuestConfigJson: s.GuestConfigJSON,
		CaCertPem:       s.CACertPEM,
		DataDir:         s.DataDir,
		RuntimeDir:      s.RuntimeDir,
		Docker:          s.Docker,
	}
	for _, m := range s.Mounts {
		p.Mounts = append(p.Mounts, &driverpb.Mount{Source: m.Source, Destination: m.Destination, ReadOnly: m.ReadOnly, Review: m.Review})
	}
	for _, sh := range s.Shadows {
		p.Shadows = append(p.Shadows, &driverpb.Shadow{GuestPath: sh.GuestPath, HostDir: sh.HostDir, File: sh.File})
	}
	for _, r := range s.ReviewPrune {
		p.ReviewPrune = append(p.ReviewPrune, &driverpb.ReviewPrune{Path: r.Path, Type: r.Type, Sha256: r.SHA256, Link: r.Link})
	}
	return p, nil
}

// specFromProto converts the Spec of a request and checks it with
// Spec.Validate. The data comes from the daemon over the plug-in socket.
func specFromProto(p *driverpb.Spec) (*Spec, error) {
	if p == nil {
		return nil, invalidf("no sandbox spec")
	}
	s := &Spec{
		ID:              p.GetId(),
		Name:            p.GetName(),
		GuestConfigJSON: p.GetGuestConfigJson(),
		CACertPEM:       p.GetCaCertPem(),
		DataDir:         p.GetDataDir(),
		RuntimeDir:      p.GetRuntimeDir(),
		Docker:          p.GetDocker(),
	}
	if im := p.GetImage(); im != nil {
		s.Image = Image{Ref: im.GetRef(), Digest: im.GetDigest(), RootfsDir: im.GetRootfsDir(), Env: im.GetEnv(), BaseDisk: im.GetBaseDisk()}
	}
	if r := p.GetResources(); r != nil {
		s.Resources = Resources{CPUs: int(r.GetCpus()), MemoryBytes: r.GetMemoryBytes(), DiskBytes: r.GetDiskBytes()}
	}
	// Check the counts before the copies, so that a large request does
	// not make large lists first.
	if len(p.GetMounts()) > MaxMounts || len(p.GetShadows()) > MaxShadows || len(p.GetReviewPrune()) > MaxReviewPrune {
		return nil, invalidf("the spec has too many mounts, shadow folders or prune items")
	}
	for _, m := range p.GetMounts() {
		if m == nil {
			return nil, invalidf("the spec has an empty mount")
		}
		s.Mounts = append(s.Mounts, Mount{Source: m.GetSource(), Destination: m.GetDestination(), ReadOnly: m.GetReadOnly(), Review: m.GetReview()})
	}
	for _, sh := range p.GetShadows() {
		if sh == nil {
			return nil, invalidf("the spec has an empty shadow folder")
		}
		s.Shadows = append(s.Shadows, Shadow{GuestPath: sh.GetGuestPath(), HostDir: sh.GetHostDir(), File: sh.GetFile()})
	}
	if n := len(p.GetReviewPrune()); n > 0 {
		s.ReviewPrune = make([]ReviewPrune, 0, n)
	}
	for _, r := range p.GetReviewPrune() {
		if r == nil {
			return nil, invalidf("the spec has an empty prune item")
		}
		s.ReviewPrune = append(s.ReviewPrune, ReviewPrune{Path: r.GetPath(), Type: r.GetType(), SHA256: r.GetSha256(), Link: r.GetLink()})
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

// validPluginName accepts the backend name of a plug-in in the settings:
// 1 to 32 lower-case letters, digits and "-", and the first character is
// a letter.
func validPluginName(s string) bool {
	if s == "" || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// hostToProto checks h and converts it for the Info request.
func hostToProto(h Host) (*driverpb.InfoRequest, error) {
	if err := h.validate(); err != nil {
		return nil, err
	}
	return &driverpb.InfoRequest{
		Name:          h.Name,
		DaemonVersion: h.Version,
		Protocol:      uint32(h.Protocol),
		SandboxesDir:  h.SandboxesDir,
		RuntimeDir:    h.RuntimeDir,
		StateDir:      h.StateDir,
	}, nil
}

// hostFromProto converts and checks the Info request.
func hostFromProto(r *driverpb.InfoRequest) (Host, error) {
	if r == nil {
		return Host{}, invalidf("no host information")
	}
	h := Host{
		Name:         r.GetName(),
		Version:      r.GetDaemonVersion(),
		Protocol:     int(min(r.GetProtocol(), math.MaxInt32)),
		SandboxesDir: r.GetSandboxesDir(),
		RuntimeDir:   r.GetRuntimeDir(),
		StateDir:     r.GetStateDir(),
	}
	if err := h.validate(); err != nil {
		return Host{}, err
	}
	return h, nil
}

func (h Host) validate() error {
	if !validPluginName(h.Name) {
		return invalidf("the plug-in name must be 1 to 32 lower-case letters, digits and \"-\", and start with a letter")
	}
	if err := checkText("the daemon version", h.Version, maxVersion); err != nil {
		return err
	}
	if h.Protocol < 0 {
		return invalidf("the protocol version cannot be negative")
	}
	if err := checkHostPath("the sandboxes folder", h.SandboxesDir, true); err != nil {
		return err
	}
	if err := checkHostPath("the runtime folder", h.RuntimeDir, true); err != nil {
		return err
	}
	return checkHostPath("the state folder", h.StateDir, true)
}

// infoToProto checks the Info of driver d and converts it for the reply.
// It adds the capabilities of the optional interfaces of d, and refuses a
// capability of an optional interface that d does not implement.
func infoToProto(i Info, d Driver) (*driverpb.InfoResponse, error) {
	if !validWord(string(i.Kind)) {
		return nil, invalidf("the driver gives no valid kind")
	}
	caps := make([]string, 0, len(i.Capabilities)+len(interfaceCaps))
	for _, c := range i.Capabilities {
		if !validWord(string(c)) {
			return nil, invalidf("the driver gives a capability that is not a valid word")
		}
		caps = append(caps, string(c))
	}
	for _, ic := range interfaceCaps {
		has := ic.ok(d)
		if !has && slices.Contains(caps, string(ic.c)) {
			return nil, invalidf("the driver lists the capability %s but does not implement its interface", ic.c)
		}
		if has {
			caps = append(caps, string(ic.c))
		}
	}
	slices.Sort(caps)
	caps = slices.Compact(caps)
	if slices.Contains(caps, string(CapBaseDisk)) && !slices.Contains(caps, string(CapDiskBuild)) {
		return nil, invalidf("the driver has the capability %s but does not implement DiskBuilder", CapBaseDisk)
	}
	if len(caps) > MaxCapabilities {
		return nil, invalidf("the driver lists %d capabilities; the limit is %d", len(caps), MaxCapabilities)
	}
	return &driverpb.InfoResponse{
		Protocol:     ProtocolVersion,
		Kind:         string(i.Kind),
		Capabilities: caps,
		Version:      cleanText(i.Version, maxVersion),
	}, nil
}

// infoFromProto checks and cleans the Info reply.
func infoFromProto(r *driverpb.InfoResponse) (Info, error) {
	if r == nil {
		return Info{}, invalidf("the plug-in sent no information")
	}
	if r.GetProtocol() != ProtocolVersion {
		return Info{}, invalidf("the plug-in has protocol version %d; this daemon has version %d", r.GetProtocol(), ProtocolVersion)
	}
	if !validWord(r.GetKind()) {
		return Info{}, invalidf("the plug-in sent no valid kind")
	}
	if len(r.GetCapabilities()) > MaxCapabilities {
		return Info{}, invalidf("the plug-in sent %d capabilities; the limit is %d", len(r.GetCapabilities()), MaxCapabilities)
	}
	info := Info{Protocol: ProtocolVersion, Kind: Kind(r.GetKind()), Version: cleanText(r.GetVersion(), maxVersion)}
	for _, c := range r.GetCapabilities() {
		if !validWord(c) {
			return Info{}, invalidf("the plug-in sent a capability that is not a valid word")
		}
		if !info.Has(Capability(c)) {
			info.Capabilities = append(info.Capabilities, Capability(c))
		}
	}
	if info.Has(CapBaseDisk) && !info.Has(CapDiskBuild) {
		return Info{}, invalidf("the plug-in sent the capability %s without %s", CapBaseDisk, CapDiskBuild)
	}
	slices.Sort(info.Capabilities)
	return info, nil
}

// normCheck cleans and limits a Check. Both sides use it.
func normCheck(c Check) Check {
	out := Check{Available: c.Available, Reason: cleanText(c.Reason, MaxText)}
	for _, l := range c.Limited {
		if len(out.Limited) == MaxLimited {
			break
		}
		if l = cleanText(l, maxWord); l != "" {
			out.Limited = append(out.Limited, l)
		}
	}
	if len(c.Details) > 0 {
		keys := make([]string, 0, len(c.Details))
		for k := range c.Details {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out.Details = make(map[string]string, min(len(keys), MaxDetails))
		for _, k := range keys {
			if len(out.Details) == MaxDetails {
				break
			}
			if ck := cleanText(k, maxWord); ck != "" {
				out.Details[ck] = cleanText(c.Details[k], MaxText)
			}
		}
	}
	return out
}

func checkToProto(c Check) *driverpb.CheckResponse {
	c = normCheck(c)
	return &driverpb.CheckResponse{Available: c.Available, Reason: c.Reason, Limited: c.Limited, Details: c.Details}
}

func checkFromProto(r *driverpb.CheckResponse) Check {
	if r == nil {
		return Check{Reason: "the plug-in sent no check result"}
	}
	// normCheck reads at most MaxLimited items and MaxDetails keys after
	// the sort, so a large reply cannot make large results.
	return normCheck(Check{Available: r.GetAvailable(), Reason: r.GetReason(), Limited: r.GetLimited(), Details: r.GetDetails()})
}

// checkPID checks a process ID of a status.
func checkPID(pid int64) bool { return pid >= 0 && pid <= math.MaxInt32 }

func statusToProto(s Status) (*driverpb.StatusResponse, error) {
	var st driverpb.State
	switch s.State {
	case StateRunning:
		st = driverpb.State_STATE_RUNNING
	case StateStopped:
		st = driverpb.State_STATE_STOPPED
	default:
		return nil, invalidf("the driver gives the state %q; it must be %q or %q", cleanText(string(s.State), maxWord), StateRunning, StateStopped)
	}
	if !checkPID(int64(s.HelperPID)) || !checkPID(int64(s.GuestPID)) {
		return nil, invalidf("the driver gives a process ID that is not valid")
	}
	r := &driverpb.StatusResponse{
		State:             st,
		HelperPid:         int64(s.HelperPID),
		GuestPid:          int64(s.GuestPID),
		Message:           cleanText(s.Message, MaxText),
		LimitsApplied:     s.LimitsApplied,
		StartedAtUnixNano: unixNano(s.StartedAt),
	}
	return r, nil
}

// unixNano returns t in nanoseconds since the Unix epoch, or 0 for the
// zero time and for a time outside the range of int64.
func unixNano(t time.Time) int64 {
	if t.IsZero() || t.Before(time.Unix(0, 1)) || t.After(time.Unix(0, math.MaxInt64)) {
		return 0
	}
	return t.UnixNano()
}

func statusFromProto(r *driverpb.StatusResponse) (Status, error) {
	if r == nil {
		return Status{}, invalidf("the plug-in sent no status")
	}
	var s Status
	switch r.GetState() {
	case driverpb.State_STATE_RUNNING:
		s.State = StateRunning
	case driverpb.State_STATE_STOPPED:
		s.State = StateStopped
	default:
		return Status{}, invalidf("the plug-in sent a state that is not known")
	}
	if !checkPID(r.GetHelperPid()) || !checkPID(r.GetGuestPid()) {
		return Status{}, invalidf("the plug-in sent a process ID that is not valid")
	}
	if r.GetStartedAtUnixNano() < 0 {
		return Status{}, invalidf("the plug-in sent a start time before 1970")
	}
	s.HelperPID = int(r.GetHelperPid())
	s.GuestPID = int(r.GetGuestPid())
	if n := r.GetStartedAtUnixNano(); n > 0 {
		s.StartedAt = time.Unix(0, n)
	}
	s.Message = cleanText(r.GetMessage(), MaxText)
	if r.LimitsApplied != nil {
		v := r.GetLimitsApplied()
		s.LimitsApplied = &v
	}
	return s, nil
}

func endpointsToProto(e Endpoints) (*driverpb.EndpointsResponse, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	return &driverpb.EndpointsResponse{HelperSocket: e.HelperSocket, GuestSocket: e.GuestSocket}, nil
}

func endpointsFromProto(r *driverpb.EndpointsResponse) (Endpoints, error) {
	if r == nil {
		return Endpoints{}, invalidf("the plug-in sent no sockets")
	}
	e := Endpoints{HelperSocket: r.GetHelperSocket(), GuestSocket: r.GetGuestSocket()}
	if err := e.validate(); err != nil {
		return Endpoints{}, err
	}
	return e, nil
}

func (e Endpoints) validate() error {
	if err := checkReplyPath("the helper socket", e.HelperSocket); err != nil {
		return err
	}
	return checkReplyPath("the guest agent socket", e.GuestSocket)
}

func exportToProto(id string, o ExportOptions) (*driverpb.ExportChangesRequest, error) {
	if !ValidID(id) {
		return nil, invalidf("the sandbox ID must be 12 lower-case hex digits")
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	return &driverpb.ExportChangesRequest{Id: id, Exclude: o.Exclude, MaxBytes: o.MaxBytes, MaxEntries: o.MaxEntries}, nil
}

func exportFromProto(r *driverpb.ExportChangesRequest) (ExportOptions, error) {
	if len(r.GetExclude()) > MaxExclude {
		return ExportOptions{}, invalidf("the export has too many excluded paths")
	}
	o := ExportOptions{Exclude: r.GetExclude(), MaxBytes: r.GetMaxBytes(), MaxEntries: r.GetMaxEntries()}
	if err := o.Validate(); err != nil {
		return ExportOptions{}, err
	}
	return o, nil
}

// statsToProto limits the counts of an export for the reply.
func statsToProto(st ExportStats) *driverpb.ExportStats {
	p := &driverpb.ExportStats{Entries: max(st.Entries, 0), Bytes: max(st.Bytes, 0)}
	total := 0
	for _, s := range st.Skipped {
		s = limitUTF8(s, MaxPath)
		if len(p.Skipped) == MaxSkipped || total+len(s) > maxSkippedBytes {
			break
		}
		total += len(s)
		p.Skipped = append(p.Skipped, s)
	}
	return p
}

// statsFromProto checks and cleans the counts of an export.
func statsFromProto(r *driverpb.ExportStats) (ExportStats, error) {
	if r.GetEntries() < 0 || r.GetBytes() < 0 {
		return ExportStats{}, invalidf("the plug-in sent negative export counts")
	}
	if len(r.GetSkipped()) > MaxSkipped {
		return ExportStats{}, invalidf("the plug-in sent %d skipped paths; the limit is %d", len(r.GetSkipped()), MaxSkipped)
	}
	st := ExportStats{Entries: r.GetEntries(), Bytes: r.GetBytes()}
	for _, s := range r.GetSkipped() {
		st.Skipped = append(st.Skipped, cleanText(s, MaxPath))
	}
	return st, nil
}

func layersToProto(layers []Layer, dst string) (*driverpb.BuildDiskRequest, error) {
	if err := checkDiskLayers(layers, dst); err != nil {
		return nil, err
	}
	r := &driverpb.BuildDiskRequest{Dst: dst}
	for _, l := range layers {
		r.Layers = append(r.Layers, &driverpb.Layer{Path: l.Path, Digest: l.Digest, MediaType: l.MediaType, Size: l.Size})
	}
	return r, nil
}

func layersFromProto(r *driverpb.BuildDiskRequest) ([]Layer, string, error) {
	if len(r.GetLayers()) > MaxLayers {
		return nil, "", invalidf("the image has too many layers")
	}
	layers := make([]Layer, 0, len(r.GetLayers()))
	for _, l := range r.GetLayers() {
		if l == nil {
			return nil, "", invalidf("the request has an empty layer")
		}
		layers = append(layers, Layer{Path: l.GetPath(), Digest: l.GetDigest(), MediaType: l.GetMediaType(), Size: l.GetSize()})
	}
	if err := checkDiskLayers(layers, r.GetDst()); err != nil {
		return nil, "", err
	}
	return layers, r.GetDst(), nil
}
