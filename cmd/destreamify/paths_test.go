package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses %AppData%")
	}
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if got := dataDir(); got != filepath.Join(xdg, "destreamify") {
		t.Errorf("with XDG_CONFIG_HOME: %s", got)
	}
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)
	if got := dataDir(); got != filepath.Join(home, ".config", "destreamify") {
		t.Errorf("default: %s", got)
	}
	if got := tildePath(filepath.Join(home, ".config", "destreamify", "logs.txt")); got != filepath.Join("~", ".config", "destreamify", "logs.txt") {
		t.Errorf("tildePath: %s", got)
	}
}

func TestMigrateLegacyState(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	_ = os.WriteFile(stateName, []byte(`{"results":[]}`), 0o644)
	_ = os.WriteFile(stateName+".lock", nil, 0o644)
	target := filepath.Join(t.TempDir(), "cfg", "destreamify", stateName)

	var logged int
	logf := func(string, ...any) { logged++ }
	if err := migrateLegacyState(target, logf); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != `{"results":[]}` {
		t.Fatalf("not moved: %q %v", b, err)
	}
	for _, p := range []string{stateName, stateName + ".lock"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s left behind", p)
		}
	}
	if logged != 1 {
		t.Errorf("logged %d times", logged)
	}

	// an existing target is never overwritten
	_ = os.WriteFile(stateName, []byte("old"), 0o644)
	if err := migrateLegacyState(target, logf); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != `{"results":[]}` {
		t.Errorf("target overwritten: %q", b)
	}
	if _, err := os.Stat(stateName); err != nil {
		t.Errorf("legacy file should stay when target exists: %v", err)
	}
}
