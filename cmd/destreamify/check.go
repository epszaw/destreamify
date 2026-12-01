package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func checkCmd(g *globalFlags) *cobra.Command {
	var downloads string
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Verify slskd is reachable and logged in to Soulseek",
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := g.client().Server(cmd.Context())
			if err != nil {
				return fmt.Errorf("slskd at %s: %w", g.slskdURL, err)
			}
			fmt.Printf("slskd:     %s\n", g.slskdURL)
			fmt.Printf("soulseek:  %s (connected=%v, logged in=%v)\n", s.State, s.IsConnected, s.IsLoggedIn)
			if !s.IsLoggedIn {
				return fmt.Errorf("slskd is not logged in to Soulseek; check SLSK_USERNAME/SLSK_PASSWORD")
			}
			logf := func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
			if err := ensureSlskd(cmd.Context(), g.client(), g.slskdURL, downloads, logf); err != nil {
				fmt.Printf("downloads: %s — PROBLEM\n", downloads)
				return err
			}
			fmt.Printf("downloads: %s (slskd writes here)\n", downloads)
			return nil
		},
	}
	cmd.Flags().StringVar(&downloads, "slskd-downloads", "data/slskd/downloads", "slskd downloads directory on this machine")
	return cmd
}
