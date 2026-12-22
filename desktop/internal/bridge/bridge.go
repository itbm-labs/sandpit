// Package bridge connects the front end of the desktop app to the daemon
// for the data that bound calls do not carry:
//
//   - Forwarder reads the event stream of the daemon (GET /v1/events) and
//     sends it to the page as the Wails events EventEvents and
//     EventDaemon, in batches of at most MaxBatchEvents events per 250 ms.
//   - AttachHandler serves the Wails stream services.StreamAttach. It
//     connects a terminal of the page to a command session in a sandbox
//     with the attach WebSocket of the daemon. The frames are the frames
//     of the daemon (see DecodeClientFrame and the Frame constants).
//
// Data from the page is untrusted: a page that an attacker changes can
// send any frame. The handler accepts only the frames of
// DecodeClientFrame, only sessions that TerminalService.Open made in this
// app run, and at most MaxStreams streams.
//
// The package does not import Wails: package app gives it an Emitter and
// the stream connections (Conn), so that its tests need no GTK.
package bridge
