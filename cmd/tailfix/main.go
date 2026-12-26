// Command tailfix watches logs for errors and opens draft pull requests with fixes.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/MarioCroSite/tailfix/internal/app"
)

// version is set by release builds through -ldflags.
var version string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := newRootCmd().ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(1) // cobra has printed the error
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:          "tailfix",
		Short:        "Finds errors in Loki logs and opens draft pull requests with fixes",
		Version:      buildVersion(),
		SilenceUsage: true,
	}
	var cfgPath string
	run := &cobra.Command{
		Use:   "run",
		Short: "Start the agent",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.Run(cmd.Context(), cfgPath)
		},
	}
	run.Flags().StringVar(&cfgPath, "config", "config.yaml", "path to config YAML file")
	root.AddCommand(run)
	return root
}

// buildVersion falls back to the module version, which "go install" records.
func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
