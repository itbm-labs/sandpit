// Command ctrprobe is the program in the containers of the Docker tests of
// the e2e suite. It is a static program, so that it runs in an image with
// no other file.
//
// Usage:
//
//	ctrprobe unix-serve PATH    answer "unix-ok" on a Unix socket
//	ctrprobe unix-get PATH      print the answer of a Unix socket
//	ctrprobe http-serve ADDR    answer "http-ok" to each HTTP request
//	ctrprobe get URL SECONDS    print the answer of an HTTP or HTTPS server
//
// unix-serve makes the parent folder of the socket. get uses the CA
// certificates of the container, as each Go program does. It fails when it
// has no answer after SECONDS.
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "ctrprobe:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 2 {
		return errors.New("give a mode and its argument")
	}
	switch mode, arg := args[0], args[1]; mode {
	case "unix-serve":
		return unixServe(arg)
	case "unix-get":
		return unixGet(arg)
	case "http-serve":
		return http.ListenAndServe(arg, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintln(w, "http-ok")
		}))
	case "get":
		if len(args) != 3 {
			return errors.New("usage: ctrprobe get URL SECONDS")
		}
		n, err := strconv.Atoi(args[2])
		if err != nil {
			return err
		}
		return get(arg, time.Duration(n)*time.Second)
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
}

func unixServe(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		fmt.Fprintln(c, "unix-ok")
		c.Close()
	}
}

func unixGet(path string) error {
	c, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = io.Copy(os.Stdout, c)
	return err
}

func get(url string, timeout time.Duration) error {
	c := &http.Client{Timeout: timeout}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}
