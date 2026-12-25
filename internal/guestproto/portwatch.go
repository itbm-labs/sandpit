package guestproto

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"
)

// The listening ports of the guest.
//
// The daemon opens one OpPortWatch stream for each running sandbox. The
// guest agent answers OK, and then writes a PortList frame with all TCP
// ports that a program in the guest listens on and that an OpPortForward
// call can reach. It writes a new frame, with the full list again, each
// time the list changes. The stream stays open until one side closes it.
// The daemon writes nothing after the request.
//
// The guest agent examines the ports only while such a stream is open.
//
// A PortList frame comes from the guest and is untrusted.

// Operation, feature and limits of the listening ports.
const (
	// OpPortWatch reports the listening ports. Feature: FeaturePortWatch.
	OpPortWatch = "port.watch"
	// FeaturePortWatch is the feature of OpPortWatch.
	FeaturePortWatch = "port-watch"
	// MaxPortList is the largest number of ports in a PortList.
	MaxPortList = 64
	// MaxPortProcess is the longest ListenPort.Process in bytes.
	MaxPortProcess = 32
)

// maxPortListFrame is the largest PortList frame that ReadPortList reads.
// JSON can write a byte of the process name as 6 bytes.
const maxPortListFrame = 32 << 10

// ListenPort is one TCP port that a program in the guest listens on.
type ListenPort struct {
	Port uint16 `json:"port"`
	// Process is the name of the program, for example "node". It is empty
	// when the guest agent cannot find the program.
	Process string `json:"process,omitempty"`
	// Agent tells that the coding agent itself listens on the port, for
	// example for its own login or its editor plug-in, and not a program
	// that the agent or the user started.
	Agent bool `json:"agent,omitempty"`
}

// PortList is the list of the listening ports, sorted by port.
type PortList struct {
	// Ports has at most MaxPortList items.
	Ports []ListenPort `json:"ports"`
	// More tells that the guest has more ports than the list.
	More bool `json:"more,omitempty"`
}

// Equal tells if two lists have the same ports.
func (l PortList) Equal(o PortList) bool { return l.More == o.More && slices.Equal(l.Ports, o.Ports) }

// check checks a list. The errors do not quote the data of the guest.
func (l PortList) check() error {
	if len(l.Ports) > MaxPortList {
		return fmt.Errorf("the list has %d ports; the limit is %d", len(l.Ports), MaxPortList)
	}
	last := uint16(0)
	for _, p := range l.Ports {
		switch {
		case p.Port == 0:
			return errors.New("a port is 0")
		case p.Port <= last:
			return errors.New("the ports are not sorted")
		case len(p.Process) > MaxPortProcess:
			return fmt.Errorf("a process name is longer than %d bytes", MaxPortProcess)
		case !utf8.ValidString(p.Process):
			return errors.New("a process name is not valid UTF-8")
		case slices.ContainsFunc([]rune(p.Process), isDisplayControl):
			return errors.New("a process name has a control character")
		}
		last = p.Port
	}
	return nil
}

// WritePortList writes one PortList frame. The guest agent uses it. It
// refuses a list that ReadPortList would refuse, and then writes nothing.
func WritePortList(w io.Writer, l PortList) error {
	if err := l.check(); err != nil {
		return fmt.Errorf("port list frame: %w", err)
	}
	return writeJSON(w, l)
}

// ReadPortList reads one PortList frame. The daemon uses it. It returns
// io.EOF when the stream ends before the frame. It refuses a frame of more
// than 32 KiB, a frame that is not a JSON object, more than MaxPortList
// ports, a port that is 0, ports that are not in ascending order, and a
// process name that is too long or has a control character. The errors do
// not quote the data of the guest.
func ReadPortList(r io.Reader) (PortList, error) {
	b, err := readFrameMax(r, maxPortListFrame)
	if err != nil {
		return PortList{}, err
	}
	var l PortList
	if err := decodeObject(b, &l); err != nil {
		return PortList{}, errors.New("port list frame: the frame is not a valid JSON object")
	}
	if err := l.check(); err != nil {
		return PortList{}, fmt.Errorf("port list frame: %w", err)
	}
	return l, nil
}
