package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"hackathon-backend/internal/bootstrap"
)

func main() {
	addr := flag.String("addr", envOr("PORT_ADDR", ":8080"), "HTTP listen address")
	dbPath := flag.String("db", envOr("DB_PATH", "engine.db"), "SQLite database path")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := bootstrap.Run(ctx, bootstrap.Config{
		Addr:          *addr,
		DBPath:        *dbPath,
		TwelveDataKey: os.Getenv("TWELVEDATA_API_KEY"),
		EvalToken:     os.Getenv("EVAL_TOKEN"),
		Logger:        log,
	}); err != nil {
		log.Error("server exited", "err", err)
		os.Exit(1)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
