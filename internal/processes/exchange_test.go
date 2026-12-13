package processes

import (
	"bufio"
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"
)

func TestExchangeCancelsBlockedRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	log := filepath.Join(t.TempDir(), "stderr")
	command := Command{Args: []string{"/bin/sh", "-c", `read line; echo "$line" >&2; echo ready; exec sleep 12`}}
	err := (Local{}).Exchange(ctx, command, log, func(r io.Reader, w io.Writer) error {
		if _, err := io.WriteString(w, "request\n"); err != nil {
			return err
		}
		input := bufio.NewReader(r)
		if line, err := input.ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("response %q, %v", line, err)
		}
		cancel()
		_, err := input.ReadString('\n')
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertFile(t, log, "request\n")
}
