package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/HisokaDrip/Gobble/internal/engine"
)

func TestNearestDir(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "clipheist (2)", "deeper")
	if got := nearestDir(missing); got != root {
		t.Fatalf("nearestDir(%q) = %q, want %q", missing, got, root)
	}
	if got := nearestDir(root); got != root {
		t.Fatalf("nearestDir(existing) = %q", got)
	}
	if got := nearestDir(""); got != "" {
		t.Fatalf("nearestDir(\"\") = %q", got)
	}
}

func TestChooseOutDir(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "clipheist.zip")

	empty := filepath.Join(root, "empty")
	os.Mkdir(empty, 0o755)
	if got := chooseOutDir(empty, archive); got != empty {
		t.Fatalf("empty folder: got %q", got)
	}

	busy := filepath.Join(root, "Games")
	os.MkdirAll(filepath.Join(busy, "Other Game"), 0o755)
	want := filepath.Join(busy, "clipheist")
	if got := chooseOutDir(busy, archive); got != want {
		t.Fatalf("folder with things in it: got %q, want %q", got, want)
	}
	os.Mkdir(want, 0o755)
	os.WriteFile(filepath.Join(want, "x"), nil, 0o644)
	if got := chooseOutDir(busy, archive); got != want+" (2)" {
		t.Fatalf("name taken: got %q", got)
	}
	// Picking the archive's own folder uses it, even with files in it.
	if got := chooseOutDir(want, archive); got != want {
		t.Fatalf("archive-named folder: got %q", got)
	}
}

func TestCheckFolder(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "a.txt")
	os.WriteFile(file, nil, 0o644)
	newDir := filepath.Join(root, "new", "folder")

	if r := checkFolder(`"` + newDir + `" `); r.Error != "" || r.Path != newDir {
		t.Fatalf("quoted new folder: %+v", r)
	}
	for _, bad := range []string{"", "   ", "relative/path", file, filepath.Join(root, "bad?name")} {
		if r := checkFolder(bad); r.Error == "" {
			t.Fatalf("checkFolder(%q) accepted: %+v", bad, r)
		}
	}
}

func TestPickFolderOpensAtExistingParent(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "something"), nil, 0o644)
	var gotStart string
	a := New(&Host{PickFolder: func(title, start string) (string, error) {
		gotStart = start
		if _, err := os.Stat(start); err != nil {
			return "", errors.New("dialog refuses a missing folder")
		}
		return start, nil
	}})
	r := a.PickFolder(filepath.Join(root, "clipheist (2)"), filepath.Join(root, "clipheist.zip"))
	if gotStart != root {
		t.Fatalf("dialog opened at %q, want %q", gotStart, root)
	}
	if r.Error != "" || r.Path != filepath.Join(root, "clipheist") {
		t.Fatalf("got %+v", r)
	}

	cancelled := New(&Host{PickFolder: func(string, string) (string, error) { return "", nil }})
	if r := cancelled.PickFolder(root, ""); r.Path != "" || r.Error != "" {
		t.Fatalf("cancel: %+v", r)
	}
}

func TestFolderState(t *testing.T) {
	root := t.TempDir()
	if s := engine.FolderState(filepath.Join(root, "nope")); s != engine.FolderNew {
		t.Fatal(s)
	}
	if s := engine.FolderState(root); s != engine.FolderEmpty {
		t.Fatal(s)
	}
	os.WriteFile(filepath.Join(root, "f"), nil, 0o644)
	if s := engine.FolderState(root); s != engine.FolderHasFiles {
		t.Fatal(s)
	}
}
