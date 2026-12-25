//go:build linux && gtk3

package app

// saveDialogAsks tells that the native dialog for a new file asks before it
// gives the path of a file that exists. The dialog of Wails with GTK 3 does
// not ask.
const saveDialogAsks = false
