package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

const (
	stateName = "destreamify.json"
	logsName  = "logs.txt"
)

// dataDir is where destreamify keeps its own files (state, lock, log):
// $XDG_CONFIG_HOME/destreamify or ~/.config/destreamify on Linux, macOS and
// other Unix systems, %AppData%\destreamify on Windows. When the home folder
// is unknown it falls back to the current directory.
func dataDir() string {
	if runtime.GOOS == "windows" {
		if d, err := os.UserConfigDir(); err == nil {
			return filepath.Join(d, "destreamify")
		}
		return "."
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "destreamify")
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".config", "destreamify")
	}
	return "."
}

// tildePath shortens a path inside the home folder to ~/…, for display.
func tildePath(p string) string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return p
	}
	if rel, err := filepath.Rel(h, p); err == nil && filepath.IsLocal(rel) {
		return filepath.Join("~", rel)
	}
	return p
}

// ensureParent creates the folder that will hold path.
func ensureParent(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating folder for %s: %w", path, err)
	}
	return nil
}

// migrateLegacyState moves destreamify.json from the current directory, where
// older versions kept it, to the default state path, so earlier progress is not
// lost. It does nothing when the default state already exists.
func migrateLegacyState(state string, logf func(string, ...any)) error {
	legacy, _ := filepath.Abs(stateName)
	target, _ := filepath.Abs(state)
	if legacy == target {
		return nil
	}
	if _, err := os.Stat(legacy); err != nil {
		return nil
	}
	if _, err := os.Stat(target); err == nil {
		return nil
	}
	if err := ensureParent(target); err != nil {
		return err
	}
	if err := moveFile(legacy, target); err != nil {
		return fmt.Errorf("moving %s to %s: %w", legacy, target, err)
	}
	_ = os.Remove(legacy + ".lock")
	logf("moved the state file from %s to %s", legacy, target)
	return nil
}

// moveFile renames src to dst, copying when they are on different filesystems.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return os.Remove(src)
}
