package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// target is a program under test that a command of the operator starts.
type target struct {
	cmd    *exec.Cmd
	output *tail
	dir    string
	done   chan struct{}
	err    error
}

// tail keeps the end of what a command prints.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 8192 {
		t.buf = bytes.Clone(t.buf[len(t.buf)-8192:])
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// startTarget runs command with a shell. The environment tells it what to
// do; see README.md.
func startTarget(command, listen string, dial []string, publishers []string) (*target, error) {
	dir, err := os.MkdirTemp("", "obie-interop-")
	if err != nil {
		return nil, err
	}
	t := &target{cmd: exec.Command("/bin/sh", "-c", command), output: &tail{}, dir: dir, done: make(chan struct{})} // #nosec G204 -- the operator's own command.
	t.cmd.Env = append(os.Environ(), "INTEROP_DIR="+dir, "INTEROP_LISTEN="+listen, "INTEROP_DIAL="+strings.Join(dial, " "),
		"INTEROP_PUBLISHERS="+strings.Join(publishers, " "))
	t.cmd.Stdout, t.cmd.Stderr = t.output, t.output
	// A group of its own, so that everything the command starts ends with it.
	t.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := t.cmd.Start(); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	go func() {
		t.err = t.cmd.Wait()
		close(t.done)
	}()
	return t, nil
}

// ended returns an error once the program has ended.
func (t *target) ended() error {
	select {
	case <-t.done:
		if t.err != nil {
			return t.err
		}
		return errors.New("exit status 0")
	default:
		return nil
	}
}

// stop ends the program and everything it started.
func (t *target) stop() {
	_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-t.done:
	case <-time.After(10 * time.Second):
	}
	_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	<-t.done
	_ = os.RemoveAll(t.dir)
}

// freeAddress returns a TCP address of this host that is free now.
func freeAddress(ctx context.Context) (string, error) {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	return fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", l.Addr().(*net.TCPAddr).Port), nil
}
