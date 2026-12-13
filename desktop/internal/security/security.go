// Package security holds the web security parts of the desktop app:
//
//   - Middleware wraps the asset server of the app. It sets the
//     Content-Security-Policy and the other security headers on each
//     response, refuses frame requests, and lets through only the Wails
//     runtime calls that the app uses (see RuntimeAllowed).
//   - NewLogHandler filters the log of the app. It drops the Wails records
//     that hold the arguments and the results of bound calls, because an
//     argument can be a secret value.
//   - CleanText makes untrusted text safe to show or to log.
//
// The front end shows text from a guest only as escaped text, and never
// in a frame. The policy here is the second line of defence: a page that
// an attacker changes still cannot load a frame, a plugin or a script
// from another origin, or open a URL with no dialog.
//
// The package does not import Wails, so that its tests need no GTK.
package security

import (
	"net/http"
	"strings"
)

// CSP is the Content-Security-Policy of the app. Scripts, styles, images
// and connections come only from the app itself. Inline styles are
// allowed, because the terminal sets them. Frames, plugins, forms and a
// change of the base URL are not allowed.
const CSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; connect-src 'self'; frame-src 'none'; child-src 'none'; " +
	"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Values of the security headers.
const (
	// FrameOptions refuses each frame of an app page.
	FrameOptions = "DENY"
	// ReferrerPolicy sends no referrer.
	ReferrerPolicy = "no-referrer"
)

// frameDests are the values of Sec-Fetch-Dest that load a document or a
// plugin into a frame.
var frameDests = map[string]bool{
	"iframe":      true,
	"frame":       true,
	"embed":       true,
	"object":      true,
	"fencedframe": true,
}

// Middleware is the asset middleware of the app. It has the type of the
// Wails asset middleware. For each request, it does these steps:
//
//  1. It sets the security headers (SetHeaders).
//  2. It refuses a request for a frame, an embed or an object with 403
//     Forbidden.
//  3. It checks each Wails runtime call (path /wails/runtime) and refuses
//     a call that RuntimeAllowed does not allow with 403 Forbidden.
//
// Then it gives the request to next.
func Middleware(next http.Handler) http.Handler {
	rf := newRuntimeFilter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetHeaders(w.Header())
		if IsFrameRequest(r) {
			refuse(w, http.StatusForbidden, "The app does not show pages in frames.")
			return
		}
		if isRuntimePath(r.URL.Path) {
			rf.serve(w, r, next)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// SetHeaders sets the security headers of the app on h:
// Content-Security-Policy (CSP), X-Frame-Options (DENY),
// X-Content-Type-Options (nosniff) and Referrer-Policy (no-referrer).
func SetHeaders(h http.Header) {
	h.Set("Content-Security-Policy", CSP)
	h.Set("X-Frame-Options", FrameOptions)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", ReferrerPolicy)
}

// IsFrameRequest tells if the web view asks for r to show it in a frame,
// an embed or an object (the Sec-Fetch-Dest header).
func IsFrameRequest(r *http.Request) bool {
	for _, v := range r.Header.Values("Sec-Fetch-Dest") {
		if frameDests[strings.ToLower(strings.TrimSpace(v))] {
			return true
		}
	}
	return false
}

// refuse writes a short plain text error. The text is fixed: it holds no
// part of the request.
func refuse(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg))
}
