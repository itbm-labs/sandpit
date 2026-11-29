package guestproto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

// The frames of an OpFSEvents stream:
//
//  1. The daemon writes one FSBatch frame with WriteFSBatch.
//  2. The guest reads it with ReadFSBatch, replays the events and writes
//     one FSAck frame with WriteJSON.
//  3. The daemon reads the FSAck with ReadFSAck. Then it writes the next
//     batch.
//
// The daemon closes the stream to stop the replay.

// MaxFSRoots is the largest number of Request.Roots in an OpFSEvents
// request. The guest agent refuses a request with more roots.
const MaxFSRoots = 256

// maxFSAckFrame is the largest FSAck frame that ReadFSAck reads. The JSON
// of an FSAck from this guest agent has less than 40 bytes.
const maxFSAckFrame = 256

// fsBatchHead and fsBatchTail are the JSON around the events of an
// FSBatch. They are the same as the output of json.Marshal.
const (
	fsBatchHead = `{"events":[`
	fsBatchTail = `]}`
)

// WriteFSBatch writes one FSBatch frame with the first events of events.
// It puts in as many events as it can: at most MaxFSBatch events in a JSON
// frame of at most MaxFrame bytes. It returns the number of events in the
// frame. Write the remaining events with more calls. The guest answers
// each frame with one FSAck. With no events, WriteFSBatch writes an empty
// batch.
//
// WriteFSBatch refuses an event with an unknown kind, a path of more than
// MaxFSPath bytes, or a path that is not valid UTF-8 (JSON changes such a
// path). When it refuses an event, it writes nothing.
func WriteFSBatch(w io.Writer, events []FSEvent) (int, error) {
	buf := make([]byte, 0, 4096)
	buf = append(buf, fsBatchHead...)
	n := 0
	for n < len(events) && n < MaxFSBatch {
		if err := checkFSEvent(events[n]); err != nil {
			return 0, fmt.Errorf("file event %d: %w", n, err)
		}
		b, err := json.Marshal(events[n])
		if err != nil {
			return 0, err
		}
		size := len(buf) + len(b) + len(fsBatchTail)
		if n > 0 {
			size++ // the comma
		}
		if size > MaxFrame {
			break
		}
		if n > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
		n++
	}
	if n == 0 && len(events) > 0 {
		// A path of MaxFSPath bytes needs at most 6 bytes for each byte
		// in JSON, so one event always fits.
		return 0, errors.New("file event 0 does not fit in a frame")
	}
	buf = append(buf, fsBatchTail...)
	return n, writeFrame(w, buf)
}

// checkFSEvent checks the event before WriteFSBatch writes it.
func checkFSEvent(ev FSEvent) error {
	switch ev.Kind {
	case FSCreate, FSWrite, FSRemove, FSRename, FSAttrib, FSOverflow:
	default:
		return errors.New("the kind is not known")
	}
	if len(ev.Path) > MaxFSPath {
		return fmt.Errorf("the path has %d bytes, more than %d", len(ev.Path), MaxFSPath)
	}
	if !utf8.ValidString(ev.Path) {
		return errors.New("the path is not valid UTF-8")
	}
	return nil
}

// ReadFSBatch reads one FSBatch frame. It returns io.EOF when the stream
// ends before the frame.
//
// It refuses a frame of more than MaxFrame bytes, a batch of more than
// MaxFSBatch events, and an event with a path of more than MaxFSPath
// bytes. It reads the events one at a time, so a large frame cannot make
// it keep more than MaxFSBatch events. It does not check the kind, the
// root or the path of an event: the guest skips an event that it cannot
// replay.
func ReadFSBatch(r io.Reader) (FSBatch, error) {
	b, err := readFrame(r)
	if err != nil {
		return FSBatch{}, err
	}
	return decodeFSBatch(b)
}

// errBadFSBatch is the error of a frame that is not an FSBatch. It does not
// quote the frame.
var errBadFSBatch = errors.New("the file event batch is not valid JSON")

// decodeFSBatch decodes the JSON of an FSBatch with the limits of
// ReadFSBatch. It ignores unknown keys, as json.Unmarshal does, but it
// refuses a second "events" key.
func decodeFSBatch(b []byte) (FSBatch, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := wantFSDelim(dec, '{'); err != nil {
		return FSBatch{}, err
	}
	var batch FSBatch
	seen := false
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return FSBatch{}, errBadFSBatch
		}
		if key, _ := tok.(string); key != "events" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return FSBatch{}, errBadFSBatch
			}
			continue
		}
		if seen {
			return FSBatch{}, errors.New("the file event batch has two event lists")
		}
		seen = true
		events, err := decodeFSEvents(dec)
		if err != nil {
			return FSBatch{}, err
		}
		batch.Events = events
	}
	if err := wantFSDelim(dec, '}'); err != nil {
		return FSBatch{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return FSBatch{}, errors.New("the file event batch has data after its end")
	}
	return batch, nil
}

// decodeFSEvents decodes the value of the "events" key: a JSON array or
// null.
func decodeFSEvents(dec *json.Decoder) ([]FSEvent, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errBadFSBatch
	}
	if tok == nil {
		return nil, nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, errBadFSBatch
	}
	var events []FSEvent
	for dec.More() {
		if len(events) == MaxFSBatch {
			return nil, fmt.Errorf("the file event batch has more than %d events", MaxFSBatch)
		}
		var ev FSEvent
		if err := dec.Decode(&ev); err != nil {
			return nil, errBadFSBatch
		}
		if len(ev.Path) > MaxFSPath {
			return nil, fmt.Errorf("file event %d has a path of more than %d bytes", len(events), MaxFSPath)
		}
		events = append(events, ev)
	}
	if err := wantFSDelim(dec, ']'); err != nil {
		return nil, err
	}
	return events, nil
}

// wantFSDelim reads the next token and checks that it is the delimiter d.
func wantFSDelim(dec *json.Decoder, d json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return errBadFSBatch
	}
	if got, ok := tok.(json.Delim); !ok || got != d {
		return errBadFSBatch
	}
	return nil
}

// ReadFSAck reads the FSAck of a batch of n events. The data comes from
// the guest, so it is untrusted. ReadFSAck refuses a frame of more than
// 256 bytes. It also refuses an FSAck unless 0 <= Skipped <= N <= n. The
// guest normally gives N = n. The errors do not quote the frame.
func ReadFSAck(r io.Reader, n int) (FSAck, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return FSAck{}, err
	}
	size := binary.BigEndian.Uint32(hdr[:])
	if size > maxFSAckFrame {
		return FSAck{}, fmt.Errorf("the file event ack has %d bytes, more than %d", size, maxFSAckFrame)
	}
	buf := make([]byte, size)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return FSAck{}, err
	}
	return decodeFSAck(buf, n)
}

// decodeFSAck decodes and checks the JSON of an FSAck for a batch of n
// events.
func decodeFSAck(b []byte, n int) (FSAck, error) {
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) == 0 || t[0] != '{' {
		return FSAck{}, errors.New("the file event ack is not a JSON object")
	}
	var ack FSAck
	if err := json.Unmarshal(b, &ack); err != nil {
		return FSAck{}, errors.New("the file event ack is not valid JSON")
	}
	switch {
	case ack.N < 0 || ack.Skipped < 0:
		return FSAck{}, errors.New("the file event ack has a negative count")
	case ack.N > n:
		return FSAck{}, fmt.Errorf("the file event ack counts %d events, but the batch has %d", ack.N, n)
	case ack.Skipped > ack.N:
		return FSAck{}, fmt.Errorf("the file event ack skips %d of %d events", ack.Skipped, ack.N)
	}
	return ack, nil
}
