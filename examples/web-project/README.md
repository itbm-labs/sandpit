# A web project with a port and a database

This example is a small web server that counts its visits in a database.
The file `sandpit.yaml` describes its sandbox:

- the agent Claude Code, which works on the files of this folder,
- the published port: `http://127.0.0.1:8080` on your computer is the port
  3000 in the sandbox,
- the template `full`, which has the database server Valkey,
- a network rule for the npm registry,
- the secret that must exist before the sandbox starts.

[Environment files](../../docs/environment-files.md) explains all keys.

## Start the project

1. Copy this folder to a place of your choice, and go to the copy.
2. Put your Anthropic API key in the keychain. To log in with an account in
   place of a key, see [Quickstart](../../docs/quickstart.md):

   ```console
   $ sandpit secret set anthropic
   ```

3. Examine the plan. This command changes nothing:

   ```console
   $ sandpit env up --dry-run
   ```

4. Make and start the sandbox. The first start of the agent builds its
   template, which can take some minutes:

   ```console
   $ sandpit env up
   ```

5. Start the web server in the sandbox:

   ```console
   $ sandpit exec -d example-web -- npm start
   ```

6. Open `http://127.0.0.1:8080` in your browser.
7. Work with the agent. To leave it running and go back to your shell, push
   Ctrl-P, then Ctrl-Q:

   ```console
   $ sandpit attach example-web
   ```

## Stop the project

Stop the sandbox:

```console
$ sandpit env down
```

A sandbox that starts again does not run the `setup` lines again. Start the
database and the web server:

```console
$ sandpit env up
$ sandpit exec example-web -- sudo service valkey-server start
$ sandpit exec -d example-web -- npm start
```

To remove the sandbox and its data, run `sandpit env down --rm`. The files of
the folder stay.
