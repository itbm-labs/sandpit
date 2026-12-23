package secrets

import (
	"errors"

	"golang.org/x/sys/windows"
)

// The keychain on Windows is Credential Manager. go-keyring keeps each item
// as a generic credential with the target "<service>:<user>", for example
// "sandpit:global/openai" for the daemon and "sandpit-host:host/prod.token"
// for a store with Options.Service "sandpit-host". A credential holds at
// most 2560 bytes, so a large value goes in parts (chunks.go). The probe
// below uses the service of the daemon: it tells if Credential Manager
// works, for each service.

// errNoLogonCredentials is the error of the probe in a logon session that
// has no credentials.
var errNoLogonCredentials = errors.New("Credential Manager does not work in this logon session, for example an OpenSSH logon with a key")

// probeKeychain tells if Credential Manager works for this logon session.
// Credential Manager needs the credentials of the logon. In a session that
// has none, for example an OpenSSH logon with a key, the calls fail with
// ERROR_NO_SUCH_LOGON_SESSION. A read of a missing item can still answer
// "not found", so the probe also writes and deletes a test item. When the
// probe fails, Open uses the secret file, encrypted with DPAPI when DPAPI
// works.
func probeKeychain() error {
	if err := probeKeychainItem(); err != nil {
		return windowsKeychainError(err)
	}
	user := ScopeSystem + "/probe"
	err := withTimeout(keychainProbeTimeout, func() error {
		if err := keyringSet(keychainService, user, "probe"); err != nil {
			return err
		}
		return keyringDelete(keychainService, user)
	})
	return windowsKeychainError(err)
}

// windowsKeychainError gives a clear error for a logon session with no
// credentials.
func windowsKeychainError(err error) error {
	if errors.Is(err, windows.ERROR_NO_SUCH_LOGON_SESSION) {
		return errNoLogonCredentials
	}
	return err
}
