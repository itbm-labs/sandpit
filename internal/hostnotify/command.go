package hostnotify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// commandNotifier shows notifications with the program terminal-notifier.
// The daemon looks only at the fixed paths of the package managers, because
// a launchd agent has a short PATH.
type commandNotifier struct{ paths []string }

var errNoCommand = errors.New("the daemon needs a program to show notifications on macOS. Start the desktop app of Sandpit, or run: brew install terminal-notifier")

// groupPrefix starts the group ID of each notification of the daemon.
const groupPrefix = "sandpit."

func (c *commandNotifier) program() (string, error) {
	for _, p := range c.paths {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errNoCommand
}

func (c *commandNotifier) Show(ctx context.Context, n Notification) error {
	if n.Title == "" {
		return errNoTitle
	}
	// The program can read a value that starts with "[" or "-" in another
	// way. The title starts with the name of a sandbox. The body can hold
	// guest data, so it goes to the standard input: the program then takes
	// it as it is.
	body := n.Body
	if body == "" {
		body = " "
	}
	return c.run(ctx, body, "-title", "Sandpit", "-subtitle", n.Title, "-group", groupPrefix+n.ID)
}

func (c *commandNotifier) Remove(ctx context.Context, id string) error {
	if _, err := c.program(); err != nil {
		return nil
	}
	return c.run(ctx, "", "-remove", groupPrefix+id)
}

func (c *commandNotifier) Check(context.Context) error {
	_, err := c.program()
	return err
}

func (c *commandNotifier) Close() error { return nil }

func (c *commandNotifier) run(ctx context.Context, stdin string, args ...string) error {
	p, err := c.program()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, p, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s did not show the notification: %w", p, err)
	}
	return nil
}
