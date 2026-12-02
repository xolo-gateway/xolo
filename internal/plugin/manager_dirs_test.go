package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestManager_Start_NoDir(t *testing.T) {
	m := NewManager(string(filepath.ListSeparator), "", 0, 0, nil, nil, nil, nil, "")
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Shutdown()
	if len(m.List()) != 0 {
		t.Error("expected no plugins")
	}
}

func TestNewManager_SplitsDirList(t *testing.T) {
	sep := string(filepath.ListSeparator)
	m := NewManager("/plugins"+sep+sep+"/plugins.d"+sep, "", 0, 0, nil, nil, nil, nil, "")
	if want := []string{"/plugins", "/plugins.d"}; !slices.Equal(m.dirs, want) {
		t.Errorf("dirs = %q, want %q", m.dirs, want)
	}
}

// A missing directory in the list does not keep the others from loading.
func TestManager_Start_SkipsMissingDir(t *testing.T) {
	bin := buildDummyModel(t)
	dir := t.TempDir()
	copyExecutable(t, bin, filepath.Join(dir, "dummy-model"))

	list := strings.Join([]string{"/nonexistent/path/xolo/plugins", dir}, string(filepath.ListSeparator))
	m := NewManager(list, "", 0, 0, nil, nil, nil, nil, "")
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Shutdown()

	if got := len(m.List()); got != 1 {
		t.Fatalf("loaded %d plugins, want 1", got)
	}
}

// When two directories hold a plugin of the same name, the first one wins.
func TestManager_Start_FirstDirWinsOnSameName(t *testing.T) {
	bin := buildDummyModel(t)
	first, second := t.TempDir(), t.TempDir()
	copyExecutable(t, bin, filepath.Join(first, "dummy-model"))
	copyExecutable(t, bin, filepath.Join(second, "dummy-model-copy"))

	list := strings.Join([]string{first, second}, string(filepath.ListSeparator))
	m := NewManager(list, "", 0, 0, nil, nil, nil, nil, "")
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer m.Shutdown()

	if got := len(m.List()); got != 1 {
		t.Fatalf("loaded %d plugins, want 1", got)
	}
	_, entry := m.findEntry("dummy-model")
	if entry == nil {
		t.Fatal("dummy-model not loaded")
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(first, "dummy-model"))
	if entry.binaryPath != want {
		t.Errorf("loaded from %s, want %s", entry.binaryPath, want)
	}
}

func buildDummyModel(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a plugin binary")
	}
	if runtime.GOOS == "windows" {
		t.Skip("plugins are not supported on Windows")
	}
	out := filepath.Join(t.TempDir(), "dummy-model")
	cmd := exec.Command("go", "build", "-o", out, "../../plugins/dummy-model")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build dummy-model: %v\n%s", err, b)
	}
	return out
}

func copyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode goes through the umask: set the executable bit
	// explicitly, or scanDir skips the copy.
	if err := os.Chmod(dst, 0o755); err != nil {
		t.Fatal(err)
	}
}
