package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"destreamify"
)

func TestWriteCompose(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer

	// A directory gets compose.yml and .env.example.
	if err := writeCompose(&out, dir, false); err != nil {
		t.Fatal(err)
	}
	compose := filepath.Join(dir, "compose.yml")
	if b, err := os.ReadFile(compose); err != nil || !bytes.Equal(b, destreamify.Compose) {
		t.Fatalf("compose.yml: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".env.example")); err != nil || !bytes.Equal(b, destreamify.EnvExample) {
		t.Fatalf(".env.example: %v", err)
	}
	if !strings.Contains(out.String(), "docker compose up -d") || !strings.Contains(out.String(), "cd "+dir) {
		t.Errorf("next steps:\n%s", out.String())
	}
	if !bytes.Contains(destreamify.Compose, []byte("slskd/slskd")) || !bytes.Contains(destreamify.EnvExample, []byte("SLSKD_API_KEY=")) {
		t.Error("embedded files look wrong")
	}

	// No overwrite without --force.
	if err := writeCompose(&out, dir, false); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second write: %v", err)
	}
	os.WriteFile(compose, []byte("old"), 0o644)
	os.WriteFile(filepath.Join(dir, ".env.example"), []byte("mine"), 0o644)
	out.Reset()
	if err := writeCompose(&out, dir, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(compose); !bytes.Equal(b, destreamify.Compose) {
		t.Error("--force did not overwrite compose.yml")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".env.example")); string(b) != "mine" {
		t.Error(".env.example must never be overwritten")
	}

	// A file path, in a folder that does not exist yet.
	out.Reset()
	file := filepath.Join(dir, "new", "slskd.yml")
	if err := writeCompose(&out, file, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Error(err)
	}
	if !strings.Contains(out.String(), "docker compose -f slskd.yml up -d") {
		t.Errorf("custom name needs -f:\n%s", out.String())
	}
	// A trailing slash means a folder, even a new one.
	if err := writeCompose(&out, filepath.Join(dir, "other")+"/", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other", "compose.yml")); err != nil {
		t.Error(err)
	}
}
