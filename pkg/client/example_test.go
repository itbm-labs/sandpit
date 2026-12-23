package client_test

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// This example makes a sandbox, waits for it, runs a command in it, and
// gets the exit code. It uses the fake daemon of package clienttest; use
// client.New("") for the local daemon.
func Example() {
	fake, err := clienttest.Start()
	if err != nil {
		log.Fatal(err)
	}
	defer fake.Close()

	ctx := context.Background()
	c, err := client.New(fake.Host())
	if err != nil {
		log.Fatal(err)
	}

	// Make the sandbox. The call returns a long operation.
	dir := "/home/me/src/my-app"
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &dir})
	if err != nil {
		log.Fatal(err)
	}
	op, err = c.Wait(ctx, op.Id)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("sandbox:", op.Sandbox.Name, op.Sandbox.State)

	// Run a command and attach to it.
	cmd := []string{"echo", "hello from the sandbox"}
	x, err := c.CreateExec(ctx, op.Sandbox.Name, api.ExecCreate{Cmd: &cmd})
	if err != nil {
		log.Fatal(err)
	}
	s, err := c.Attach(ctx, x.Id, client.AttachOptions{Stdout: os.Stdout, Stderr: os.Stderr})
	if err != nil {
		log.Fatal(err)
	}
	code, err := s.Wait()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("exit code:", code)
	// Output:
	// sandbox: claude-my-app running
	// hello from the sandbox
	// exit code: 0
}

// This example copies a folder out of a sandbox. The tar stream comes from
// the guest, so ExtractTar checks each entry. Rename is the expected top
// name: with it, the stream can write only ./out, and not other names in
// the current folder.
func ExampleExtractTar() {
	c, err := client.New("")
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	rc, err := c.CopyFrom(ctx, "claude-my-app", "/home/agent/workspace/out", false)
	if err != nil {
		log.Fatal(err)
	}
	defer rc.Close()
	if err := client.ExtractTar(rc, ".", client.ExtractOptions{Rename: "out"}); err != nil {
		log.Fatal(err)
	}
}

// This example prints network decisions as they come.
func ExampleClient_Events() {
	c, err := client.New("")
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	s, err := c.Events(ctx, client.EventFilter{Types: []string{"network.decision"}})
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	for {
		ev, err := s.Next()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(ev.Seq, ev.Type, ev.Data["host"], ev.Data["decision"])
	}
}
