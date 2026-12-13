package processes

import (
	"context"
	"io"
	"os"
	"time"
)

// Exchange runs a short-lived, bidirectional protocol. The callback owns the
// conversation, not the lifetime of the child. Returning ends the whole group.
func (Local) Exchange(ctx context.Context, command Command, log string, communicate func(io.Reader, io.Writer) error) error {
	stderr, err := os.Create(log)
	if err != nil {
		return err
	}
	defer stderr.Close()
	cmd, err := makeCommand(ctx, command)
	if err != nil {
		return err
	}
	cmd.Stderr = stderr
	in, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer in.Close()
	defer writer.Close()
	reader, out, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	defer out.Close()
	cmd.Stdin, cmd.Stdout = in, out
	if err := cmd.Start(); err != nil {
		return err
	}
	in.Close()
	out.Close()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	defer func() {
		stopGroup(cmd.Process.Pid, time.Second)
		<-done
	}()
	// Close our ends to unblock either a read or a write on cancellation.
	stop := context.AfterFunc(ctx, func() {
		reader.Close()
		writer.Close()
	})
	defer stop()
	err = communicate(reader, writer)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
