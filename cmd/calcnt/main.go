// Command calcnt is a Telegram bot that tracks calories and protein.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	_ "time/tzdata" // timezones work on servers without a zone database

	"calcnt/internal/bot"
	"calcnt/internal/parser"
	"calcnt/internal/store"
	"calcnt/internal/telegram"
	"calcnt/internal/tracker"
)

const (
	dbFile  = "calcnt.db"
	workDir = "agy"

	dataDirMode = 0o700 // food logs are private
)

func main() {
	if err := run(); err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := loadConfig()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := os.MkdirAll(cfg.dataDir, dataDirMode); err != nil {
		return err
	}

	db, err := store.Open(filepath.Join(cfg.dataDir, dbFile))
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer db.Close()

	agy, err := parser.New(parser.Config{
		Binary:  cfg.agyPath,
		Home:    cfg.agyHome,
		Model:   cfg.agyModel,
		WorkDir: filepath.Join(cfg.dataDir, workDir),
	})
	if err != nil {
		return fmt.Errorf("set up parser: %w", err)
	}

	tab, err := tracker.New(db, agy, cfg.timezone)
	if err != nil {
		return fmt.Errorf("%s: %w", envTimezone, err)
	}

	tg := telegram.New(cfg.token)
	me, err := tg.Me(ctx)
	if err != nil {
		return err
	}
	if err := db.UseBot(ctx, me.ID); err != nil {
		return err
	}
	if err := tg.SetCommands(ctx, bot.Commands()); err != nil {
		slog.Warn("command menu not updated", "err", err)
	}

	slog.Info("running", "bot", "@"+me.Username, "model", cfg.agyModel, "allowed_users", len(cfg.allowed))
	if len(cfg.allowed) == 0 {
		slog.Warn("nobody is allowed yet: message the bot to get your ID, then set " + envAllowed)
	}

	return bot.New(tg, tab, cfg.allowed).Run(ctx)
}
