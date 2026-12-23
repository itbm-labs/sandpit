package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func (a *app) systemPluginsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "plugins",
		Short: "List the backend driver plug-ins and their state",
		Long: `Plugins lists the driver plug-ins of the setting drivers.plugins, with
their state. Each plug-in adds a backend with its name. Use that name with
--backend, or as the setting backend.

The state is running, failed or disabled. The ERROR column tells why a
plug-in does not run. The daemon writes the output of each plug-in to
plugins/NAME.log in its data folder. The daemon reads drivers.plugins only
when it starts: restart the daemon after you change it.

-q writes only the names. --format json writes the full list, with the
full SHA-256 digests.`,
		Example: `  sandpit system plugins
  sandpit --format json system plugins`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			items, err := c.DriverPlugins(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				if items == nil {
					items = []api.DriverPlugin{}
				}
				return a.printJSON(api.DriverPluginList{Items: items})
			}
			if a.quiet {
				for _, p := range items {
					fmt.Fprintln(a.out, clean(p.Name))
				}
				return nil
			}
			if len(items) == 0 {
				fmt.Fprintln(a.out, "No driver plug-ins. Add them to the setting drivers.plugins, then restart the daemon.")
				return nil
			}
			t := newTable(a.out, "NAME", "STATE", "KIND", "SHA256", "PATH", "CAPABILITIES", "ERROR")
			for _, p := range items {
				caps := ""
				if p.Capabilities != nil {
					caps = strings.Join(*p.Capabilities, ",")
				}
				t.row(p.Name, string(p.State), str(p.Kind), shortDigest("sha256:"+p.Sha256), p.Path, caps, oneLine(str(p.Error)))
			}
			return t.flush()
		},
	}
}
