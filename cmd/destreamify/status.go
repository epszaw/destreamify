package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"destreamify/internal/report"
	"destreamify/internal/results"
)

func statusCmd(g *globalFlags) *cobra.Command {
	var list string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show playlist coverage from the state file",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := os.Stat(g.state); err != nil {
				return fmt.Errorf("state file %s: %w (run destreamify --csv or --spotify first)", g.state, err)
			}
			store, err := results.Open(g.state)
			if err != nil {
				return err
			}
			store.View(func(f *results.File) {
				if list != "" {
					report.List(os.Stdout, f, results.Status(list))
					return
				}
				report.Coverage(os.Stdout, f)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&list, "list", "", "list tracks with this status: missing, review, failed, found, error, downloaded")
	return cmd
}
