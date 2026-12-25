//go:build darwin

package hostnotify

func newNotifier() Notifier {
	return &commandNotifier{paths: []string{
		"/opt/homebrew/bin/terminal-notifier",
		"/usr/local/bin/terminal-notifier",
		"/opt/local/bin/terminal-notifier",
	}}
}
