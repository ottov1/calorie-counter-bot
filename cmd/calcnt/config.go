package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	envFile = ".env"

	envToken    = "TELEGRAM_BOT_TOKEN"
	envAllowed  = "ALLOWED_USERS"
	envDataDir  = "DATA_DIR"
	envTimezone = "DEFAULT_TIMEZONE"
	envAgyPath  = "AGY_PATH"
	envAgyHome  = "AGY_HOME"
	envAgyModel = "AGY_MODEL"

	defaultDataDir  = "data"
	defaultTimezone = "Europe/Berlin"
	defaultAgyPath  = "agy"
	defaultAgyModel = "gemini-helium-medium"
)

type config struct {
	token    string
	allowed  []int64
	dataDir  string
	timezone string
	agyPath  string
	agyHome  string
	agyModel string
}

func loadConfig() (config, error) {
	if err := loadEnvFile(envFile); err != nil {
		return config{}, err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return config{}, err
	}

	cfg := config{
		token:    os.Getenv(envToken),
		dataDir:  envOr(envDataDir, defaultDataDir),
		timezone: envOr(envTimezone, defaultTimezone),
		agyPath:  envOr(envAgyPath, defaultAgyPath),
		agyHome:  envOr(envAgyHome, filepath.Join(home, ".gemini", "antigravity-cli")),
		agyModel: envOr(envAgyModel, defaultAgyModel),
	}
	if cfg.token == "" {
		return config{}, fmt.Errorf("%s is not set", envToken)
	}

	cfg.allowed, err = parseIDs(os.Getenv(envAllowed))
	return cfg, err
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}

	return fallback
}

// parseIDs reads "123, 456".
func parseIDs(list string) ([]int64, error) {
	var ids []int64
	for field := range strings.SplitSeq(list, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}

		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a numeric Telegram ID", envAllowed, field)
		}
		ids = append(ids, id)
	}

	return ids, nil
}

// loadEnvFile reads KEY=VALUE lines. Real environment variables win.
func loadEnvFile(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()

	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("%s: expected KEY=VALUE", path)
		}

		key = strings.TrimSpace(key)
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, strings.Trim(strings.TrimSpace(value), `"'`)); err != nil {
			return err
		}
	}

	return lines.Err()
}
