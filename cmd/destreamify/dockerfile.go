package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"destreamify"

	"github.com/spf13/cobra"
)

const composeName = "compose.yml"

func dockerfileCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:     "dockerfile [path]",
		Aliases: []string{"compose"},
		Short:   "Write the docker compose file that runs slskd for destreamify",
		Long: `Writes compose.yml, which runs slskd set up for destreamify, to path: a file, or a
directory to put compose.yml in (default: the current directory). A .env.example
with the settings it needs is written next to it, unless one exists. Use it when
you have the binary without the repository.`,
		Example: `  destreamify dockerfile
  destreamify dockerfile ~/slskd
  destreamify dockerfile ~/slskd/docker-compose.yml`,
		Args: cobra.MaximumNArgs(1),
		// Writing files only: skip the root's state migration.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "."
			if len(args) == 1 {
				path = args[0]
			}
			return writeCompose(cmd.OutOrStdout(), path, force)
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "overwrite an existing compose file")
	return cmd
}

// writeCompose writes the compose file to path (a directory gets compose.yml)
// and .env.example next to it, then prints the next steps.
func writeCompose(w io.Writer, path string, force bool) error {
	st, err := os.Stat(path)
	if err == nil && st.IsDir() || strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(os.PathSeparator)) {
		path = filepath.Join(path, composeName)
	}
	if !force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists (--force overwrites it)", path)
		}
	}
	if err := ensureParent(path); err != nil {
		return err
	}
	if err := os.WriteFile(path, destreamify.Compose, 0o644); err != nil {
		return err
	}
	fmt.Fprintln(w, "wrote", path)

	dir := filepath.Dir(path)
	env := filepath.Join(dir, ".env.example")
	f, err := os.OpenFile(env, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	switch {
	case errors.Is(err, fs.ErrExist):
		fmt.Fprintln(w, "kept", env)
	case err != nil:
		return err
	default:
		_, err = f.Write(destreamify.EnvExample)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		fmt.Fprintln(w, "wrote", env)
	}

	compose := ""
	if filepath.Base(path) != composeName && filepath.Base(path) != "docker-compose.yml" {
		compose = " -f " + filepath.Base(path)
	}
	fmt.Fprintf(w, `
Next:
  cd %s
  cp .env.example .env     # fill in the Soulseek login and an API key
  docker compose%s up -d
  destreamify check

Run destreamify from that directory: it reads the API key from .env there and
finds slskd's downloads in data/slskd/downloads (or pass --slskd-downloads).
`, dir, compose)
	return nil
}
