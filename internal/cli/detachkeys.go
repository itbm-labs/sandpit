package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/detachkeys"
)

// detachFlag is the flag --detach-keys. Set checks the value, so that a bad
// value stops the command before it does something.
type detachFlag struct{ a *app }

func (f detachFlag) String() string { return "" }
func (f detachFlag) Type() string   { return "string" }

func (f detachFlag) Set(s string) error {
	keys, err := detachkeys.Parse(s)
	if err != nil {
		return err
	}
	f.a.detachSeq = &keys
	return nil
}

// addDetachKeys adds the flag --detach-keys to a command that attaches.
func (a *app) addDetachKeys(cmd *cobra.Command) {
	cmd.Flags().Var(detachFlag{a}, "detach-keys", `the keys that detach, for example ctrl-a,d; "" turns them off (default: the setting detach_keys, ctrl-p,ctrl-q)`)
}

// detachKeys returns the keys that end an attach: those of --detach-keys,
// else those of the setting detach_keys of this computer, also with a remote
// daemon. With a settings file that is not correct, the default keys work, so
// that a user can always detach.
func (a *app) detachKeys() []byte {
	if a.detachSeq != nil {
		return *a.detachSeq
	}
	text := detachkeys.Default
	if p, err := a.d.Paths(); err == nil {
		s, err := config.Load(p.SettingsFile())
		var fe *config.FileError
		switch {
		case err == nil:
			text = s.DetachKeys
		case errors.As(err, &fe):
			a.warnf("the CLI uses the detach keys %s, because it cannot read the settings: %s", detachkeys.Default, oneLine(err.Error()))
		}
	}
	keys, err := detachkeys.Parse(text)
	if err != nil {
		keys, _ = detachkeys.Parse(detachkeys.Default)
	}
	a.detachSeq = &keys
	return keys
}

// detachHint tells how to detach, for a message, or "" when no keys detach.
// what is the text after the keys, for example "to detach".
func (a *app) detachHint(what string) string {
	if t := detachkeys.Text(a.detachKeys()); t != "" {
		return " Press " + t + " " + what + "."
	}
	return ""
}
