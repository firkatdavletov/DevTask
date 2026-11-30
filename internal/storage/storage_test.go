package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestResolvePathFollowsLinkBeforeParent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("deeper/target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := ResolvePath("link/../new", root)
	if want := filepath.Join(root, "deeper", "new"); err != nil || got != want {
		t.Fatalf("resolved %q, %v; want %q", got, err, want)
	}
}

func TestWriteJSONPreservesPreviousDocumentOnEncodingError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	value := map[string]any{"summary": "План <проверен>", "tokens": json.Number("9007199254740993")}
	if err := WriteJSON(path, value); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(path, map[string]any{"invalid": make(chan int)}); err == nil {
		t.Fatal("unsupported value was written")
	}
	got, err := ReadJSON[map[string]any](path)
	if err != nil || got["summary"] != value["summary"] || got["tokens"] != value["tokens"] {
		t.Fatalf("previous document was lost: %v, %v", got, err)
	}
	text, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(text), "План <проверен>") || !strings.HasSuffix(string(text), "\n") {
		t.Fatalf("unexpected on-disk JSON: %q, %v", text, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary files leaked: %v, %v", entries, err)
	}
}

func TestConcurrentWritesPublishCompleteDocuments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	initial := strings.Repeat("а", 4096)
	if err := WriteJSON(path, initial); err != nil {
		t.Fatal(err)
	}
	b, c := strings.Repeat("b", 4096), strings.Repeat("c", 4096)
	var writers sync.WaitGroup
	for _, value := range []string{b, c} {
		writers.Go(func() {
			for range 10 {
				if err := WriteJSON(path, value); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	defer writers.Wait()
	for range 40 {
		value, err := ReadJSON[string](path)
		if err != nil || (value != initial && value != b && value != c) {
			t.Fatalf("reader saw an incomplete document: len=%d, err=%v", len(value), err)
		}
	}
}
