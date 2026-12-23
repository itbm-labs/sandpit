package sinks

import (
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/ocsf"
)

// FormatOCSF returns the formatter of the ocsf format. Its record is the
// OCSF 1.10.0 record of the event (package ocsf), on one line. meta gives
// the facts about the daemon for each record, for example the host name.
// It can be nil.
//
// Package ocsf reads only the fields that it names from the data of an
// event, so no secret value, token, code or full URL goes into a record.
// The formatter returns false for an event type that a sink cannot get,
// and for an event that has no OCSF record.
func FormatOCSF(meta func() ocsf.Meta) Formatter {
	return func(e events.Event) ([]byte, bool) {
		if !knownType(e.Type) {
			return nil, false
		}
		var m ocsf.Meta
		if meta != nil {
			m = meta()
		}
		rec, ok := ocsf.FromEvent(e, m)
		if !ok {
			return nil, false
		}
		b, err := ocsf.Marshal(rec)
		return b, err == nil
	}
}

// Formats returns the record formats of this package other than sandpit,
// for Options.Formats: the ocsf format of FormatOCSF.
func Formats(meta func() ocsf.Meta) map[string]Formatter {
	return map[string]Formatter{config.SinkFormatOCSF: FormatOCSF(meta)}
}
