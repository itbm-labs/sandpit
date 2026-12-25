# Two small kits

A kit gives a sandbox its content and its permissions. The user of the kit
sees the permissions, and allows them before Sandpit makes the sandbox.

| Folder | Kind | What it shows |
| --- | --- | --- |
| `hello` | Workload | A small image with a shell, an argument, and network access to one host. |
| `zen` | Mixin | One command that a mixin adds to a workload, and the one request that the command makes. |

[Your first kit](../../docs/kits.md#your-first-kit) explains each file.

## Build the kit and use it

1. Go to this folder.
2. Build the workload kit:

   ```console
   $ sandpit kit build -t hello-kit:1 --arg greeting=there ./hello
   ```

3. Make a sandbox from the kit. The command shows the permissions of the kit
   and asks:

   ```console
   $ sandpit run shell --name hello-box --kit hello-kit:1
   ```

4. Make a sandbox from the two folders. Sandpit builds a folder when it
   changed:

   ```console
   $ sandpit run shell --name zen-box --kit ./hello --kit ./zen
   ```

5. In the sandbox `zen-box`, run `zen`. The command prints one line from the
   GitHub API.

## Remove the sandboxes

```console
$ sandpit rm hello-box zen-box
```
