//go:build !(linux && gtk3)

package app

// saveDialogAsks tells that the native dialog for a new file asks before it
// gives the path of a file that exists.
const saveDialogAsks = true
