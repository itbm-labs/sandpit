# A program with the Python SDK

`run_in_sandbox.py` runs a command on a folder in a new sandbox. The sandbox
gets the folder in review mode: the command can change the files, but the
changes stay in the sandbox. The program shows the output of the command and
the list of changed files, and removes the sandbox. Use it to try a script or
a build that you do not trust.

The program shows these parts of the SDK:

- it makes a sandbox and waits until it runs,
- it runs a command and gets its output and its exit code,
- it reads the changes of a sandbox in review mode,
- it removes the sandbox, also after an error,
- it removes the control characters from the output, because the output of a
  sandbox is not trusted.

[SDKs](../../docs/sdks.md) explains how to connect to a daemon on another
computer. The [README of the Python SDK](../../sdk/python/README.md) has the
full reference.

## Run the program

1. Make a virtual environment, and install the SDK. The package is not on
   PyPI yet, so install it from the repository. Run the commands in the root
   folder of the repository:

   ```console
   $ python3 -m venv .venv
   $ .venv/bin/pip install ./sdk/python
   ```

2. Run a command on a folder. The option `--template` selects a small image,
   so that the first start is fast:

   ```console
   $ mkdir /tmp/demo
   $ echo hello > /tmp/demo/a.txt
   $ .venv/bin/python examples/python-sdk/run_in_sandbox.py --template alpine:3.22 \
       /tmp/demo sh -c 'cat a.txt; echo more >> a.txt; echo new > b.txt'
   hello
   Exit code 0, 2 changed files:
     modified 'a.txt'
     added 'b.txt'
   ```

3. Look at the folder. It did not change:

   ```console
   $ ls /tmp/demo
   a.txt
   $ cat /tmp/demo/a.txt
   hello
   ```
