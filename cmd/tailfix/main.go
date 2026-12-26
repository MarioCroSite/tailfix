// Command tailfix watches logs for errors and opens draft pull requests with fixes.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/MarioCroSite/tailfix/internal/app"
)

func main() {
	root := &cobra.Command{
		Use:   "tailfix",
		Short: "Real-time SRE agent — detects errors in Loki, fixes them, opens GitHub PRs",
	}

	var cfgPath string

	run := &cobra.Command{
		Use:   "run",
		Short: "Start the agent",
		RunE: func(*cobra.Command, []string) error {
			ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer cancel()
			return app.Run(ctx, cfgPath)
		},
	}
	run.Flags().StringVar(&cfgPath, "config", "config.yaml", "path to config YAML file")

	root.AddCommand(run)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
