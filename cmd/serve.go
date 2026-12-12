package cmd

import (
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"hackathon-backend/internal/bootstrap"
)

func newServeCmd() *cobra.Command {
	var addr, dbPath, uiDir string
	c := &cobra.Command{
		Use:   "serve",
		Short: "Run the HTTP API, the stream engine and the background workers",
		RunE: func(c *cobra.Command, _ []string) error {
			log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
			ctx, stop := signal.NotifyContext(c.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return bootstrap.Run(ctx, bootstrap.Config{
				Addr:          addr,
				DBPath:        dbPath,
				UIDir:         uiDir,
				TwelveDataKey: os.Getenv("TWELVEDATA_API_KEY"),
				Logger:        log,
			})
		},
	}
	c.Flags().StringVar(&addr, "addr", envOr("ADDR", ":8080"), "HTTP listen address (env ADDR)")
	c.Flags().StringVar(&dbPath, "db", envOr("DB_PATH", "engine.db"), "SQLite database path (env DB_PATH)")
	c.Flags().StringVar(&uiDir, "ui-dir", envOr("UI_DIR", "app/ui/dist"), "built UI served at / (env UI_DIR; empty disables)")
	return c
}
