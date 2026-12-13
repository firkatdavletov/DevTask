// Package processes runs commands directly, without a shell.
package processes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	captureTimeout   = 120 * time.Second
	terminationGrace = 5 * time.Second
)

type Command struct {
	Args []string
	Dir  string
	// Nil inherits the parent environment. An empty slice clears it.
	Env []string
}

type Result struct {
	ExitCode       int
	Stdout, Stderr string
}

type Logs struct {
	Stdout, Stderr string        // Empty Stderr joins the streams in Stdout.
	Input          *string       // Nil connects stdin to the null device.
	Timeout        time.Duration // Zero leaves the deadline to the context.
}

type Runner interface {
	Capture(ctx context.Context, command Command, allowFailure bool) (Result, error)
	Execute(ctx context.Context, command Command, logs Logs) (int, error)
}

type Local struct{}

type CommandError struct {
	Name, Argument string
	ExitCode       int
}

func (err *CommandError) Error() string {
	// Captured stderr, such as Git's diagnostics, can include credentials.
	return fmt.Sprintf("Команда %s %s завершилась с кодом %d.", err.Name, err.Argument, err.ExitCode)
}

func (Local) Capture(ctx context.Context, command Command, allowFailure bool) (Result, error) {
	cmd, err := makeCommand(ctx, command)
	if err != nil {
		return Result{}, err
	}
	var stdout, stderr bytes.Buffer
	var pipes commandPipes
	defer pipes.close()
	if cmd.Stdout, err = pipes.output(&stdout); err != nil {
		return Result{}, err
	}
	if cmd.Stderr, err = pipes.output(&stderr); err != nil {
		return Result{}, err
	}
	code, err := run(ctx, cmd, pipes, captureTimeout)
	if err != nil {
		return Result{}, err
	}
	if !utf8.Valid(stdout.Bytes()) || !utf8.Valid(stderr.Bytes()) {
		return Result{}, errors.New("Вывод команды содержит некорректный UTF-8.")
	}
	result := Result{code, universalNewlines(stdout.String()), universalNewlines(stderr.String())}
	if code != 0 && !allowFailure {
		arg := ""
		if len(command.Args) > 1 {
			arg = command.Args[1]
		}
		return result, &CommandError{command.Args[0], arg, code}
	}
	return result, nil
}

func (Local) Execute(ctx context.Context, command Command, logs Logs) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	stdout, err := os.Create(logs.Stdout)
	if err != nil {
		return 0, err
	}
	defer stdout.Close()
	stderr := stdout
	if logs.Stderr != "" {
		stderr, err = os.Create(logs.Stderr)
		if err != nil {
			return 0, err
		}
		defer stderr.Close()
	}

	cmd, err := makeCommand(ctx, command)
	if err != nil {
		return 0, err
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	var pipes commandPipes
	defer pipes.close()
	if logs.Input != nil {
		if cmd.Stdin, err = pipes.input(*logs.Input); err != nil {
			return 0, err
		}
	}
	return run(ctx, cmd, pipes, logs.Timeout)
}

func makeCommand(ctx context.Context, command Command) (*exec.Cmd, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(command.Args) == 0 || command.Args[0] == "" {
		return nil, errors.New("Не указана команда.")
	}
	env := command.Env
	if env == nil {
		env = os.Environ()
	}
	path, err := LookPath(command.Args[0], command.Dir, env)
	if err != nil {
		return nil, err
	}
	return &exec.Cmd{
		Path: path, Args: command.Args, Dir: command.Dir, Env: env,
		// Keep terminal signals and cleanup local to this command.
		SysProcAttr: &syscall.SysProcAttr{Setsid: true},
	}, nil
}

func run(ctx context.Context, cmd *exec.Cmd, pipes commandPipes, timeout time.Duration) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	if timeout != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var ioDone sync.WaitGroup
	for _, pipe := range pipes {
		pipe.child.Close()
		ioDone.Go(func() {
			defer pipe.parent.Close()
			pipe.copy()
		})
	}
	processID := cmd.Process.Pid
	waited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		ioDone.Wait()
		waited <- err
	}()
	select {
	case err := <-waited:
		if err == nil {
			return 0, nil
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status := exit.Sys().(syscall.WaitStatus)
			if status.Signaled() {
				return -int(status.Signal()), nil
			}
			return status.ExitStatus(), nil
		}
		return 0, err
	case <-ctx.Done():
		stopGroup(processID, terminationGrace)
		// An escaped descendant may still hold a copy of a pipe.
		for _, pipe := range pipes {
			pipe.parent.Close()
		}
		<-waited
		return 0, ctx.Err()
	}
}

func stopGroup(pid int, grace time.Duration) {
	if err := syscall.Kill(-pid, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
		return
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	for {
		select {
		case <-tick.C:
			if errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
				return
			}
		case <-deadline.C:
			// Check the group rather than the leader, which may already have exited.
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			return
		}
	}
}

func universalNewlines(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
}

// Keep ownership of the parent ends so cancellation can unblock I/O even
// when a descendant outside the process group inherited the other end.
type commandPipe struct {
	parent, child *os.File
	copy          func()
}

type commandPipes []commandPipe

func (pipes *commandPipes) output(dst io.Writer) (*os.File, error) {
	in, out, err := os.Pipe()
	if err == nil {
		*pipes = append(*pipes, commandPipe{in, out, func() { _, _ = io.Copy(dst, in) }})
	}
	return out, err
}

func (pipes *commandPipes) input(text string) (*os.File, error) {
	in, out, err := os.Pipe()
	if err == nil {
		*pipes = append(*pipes, commandPipe{out, in, func() { _, _ = io.WriteString(out, text) }})
	}
	return in, err
}

func (pipes commandPipes) close() {
	for _, pipe := range pipes {
		pipe.parent.Close()
		pipe.child.Close()
	}
}
